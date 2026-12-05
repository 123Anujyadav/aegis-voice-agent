package com.callscreen.core.auth

import com.callscreen.core.datastore.session.BlobStore
import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSession
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.network.identity.IdentityRoutes
import com.callscreen.core.network.identity.IntegrityTokens
import java.io.InterruptedIOException
import java.net.InetAddress
import java.time.Duration
import java.util.Collections
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.assertTimeoutPreemptively
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Nested
import org.junit.jupiter.api.Test

/** The sign-out budget (owner decision, A2): 20 s in all. */
private const val BUDGET = 20_000L

/** Settling a pending refresh may take at most half of it (IdentityAuthenticator.settleBudgetMillis). */
private const val SETTLE = BUDGET / 2

/** Session bytes in memory; reading them "takes" [readCost] ms of the fake clock. */
private class TimedBlobs(private val clock: AtomicLong) : BlobStore {
    @Volatile var bytes: ByteArray? = null
    @Volatile var readCost = 0L
    override suspend fun read(): ByteArray? {
        clock.addAndGet(readCost)
        return bytes
    }
    override suspend fun write(bytes: ByteArray) {
        this.bytes = bytes.copyOf()
    }
    override suspend fun clear() {
        bytes = null
    }
}

/**
 * OD-12 Android finding 5 (independent AI review of #329): the "about 20 s"
 * sign-out bound must hold end to end. That is the store read, settling a
 * pending refresh (the legacy fallback, Play Integrity and proof signing
 * included), and every logout or revoke-all attempt, proof signing included.
 *
 * Two kinds of test:
 * - **Fake clock.** The authenticator and the client share one clock, and each
 *   dependency "takes" a scripted number of ms of it: the store read, proof
 *   signing, Play Integrity, and each HTTP exchange (an interceptor advances
 *   the clock and, for a call that runs out its time, fails it as a timeout
 *   would). Every network call is recorded with the clock when it started and
 *   the whole-call timeout it was given. The invariant: no call may be able to
 *   run past the sign-out's deadline.
 * - **Real time.** A dependency that never returns (a proof or an integrity
 *   token stuck in Keystore or Play services) or a server that never answers,
 *   with a short budget. The sign-out must return within that budget and some
 *   slack, and assertTimeoutPreemptively turns a hang into a failure.
 */
@DisplayName("Sign-out: one 20 s budget, end to end (OD-12 Android finding 5)")
class SignOutBudgetTest {

    private lateinit var server: MockWebServer
    private val clock = AtomicLong(0)
    private val blobs = TimedBlobs(clock)
    private val store = EncryptedSessionStore(TestSessionKey(), blobs)
    private val now = 1_760_000_000L

    private val sessionId = "sess_" + "b".repeat(64)
    private val rt1 = "1".repeat(64)
    private val rt2 = "2".repeat(64)
    private val op = "%032x".format(7)

    /** How long each proof "takes" to sign, by route. */
    private var proofCost: (String) -> Long = { 0L }
    private val proofsSigned = AtomicInteger()

    /** How long a Play Integrity token "takes"; how many were asked for. */
    private var integrityCost = 0L
    private val integrityAsked = AtomicInteger()

    /** What each HTTP exchange "takes", by route; a route in [timesOut] uses all of its time and fails. */
    private var httpCost: (String) -> Long = { 0L }
    private var timesOut: Set<String> = emptySet()

    /** A network call: its route, the fake clock when it started, and its whole-call timeout (ms). */
    private data class Sent(val route: String, val at: Long, val timeout: Long)

    private val sent: MutableList<Sent> = Collections.synchronizedList(mutableListOf())
    private val hookRuns = AtomicInteger()

    /** Released after every test, so no fake left blocking holds a thread. */
    private val stuck = CountDownLatch(1)

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() {
        stuck.countDown()
        server.shutdown()
    }

    private fun interceptingClient(clockMillis: () -> Long, proofs: DeviceProofs, integrity: IntegrityTokens): IdentityClient {
        val http = IdentityClient.defaultHttpClient().newBuilder()
            .readTimeout(15_000, TimeUnit.MILLISECONDS)
            .addInterceptor { chain ->
                val route = chain.request().url.encodedPath
                val timeout = chain.call().timeout().timeoutNanos() / 1_000_000
                sent += Sent(route, clockMillis(), timeout)
                if (route in timesOut) {
                    clock.addAndGet(timeout)
                    throw InterruptedIOException("timeout")
                }
                clock.addAndGet(httpCost(route))
                chain.proceed(chain.request())
            }
            .build()
        return IdentityClient(server.ipv4Origin(), proofs, integrity, httpClient = http, elapsedMillis = clockMillis)
    }

    /** An authenticator on the fake clock. */
    private fun authenticator(retry: SignOutRetry = SignOutRetry()): IdentityAuthenticator {
        val proofs = DeviceProofs { _, htu ->
            clock.addAndGet(proofCost(java.net.URI(htu).path))
            "proof-${proofsSigned.incrementAndGet()}"
        }
        val integrity = IntegrityTokens { _ ->
            integrityAsked.incrementAndGet()
            clock.addAndGet(integrityCost)
            "integrity-token"
        }
        return IdentityAuthenticator(
            interceptingClient({ clock.get() }, proofs, integrity),
            store,
            nowSeconds = { now },
            io = Dispatchers.IO,
            onSignedOut = { hookRuns.incrementAndGet() },
            signOutRetry = retry,
            sleep = { clock.addAndGet(it) },
            elapsedMillis = { clock.get() },
        )
    }

    /** A stored session; with [pending], a refresh left unresolved by a lost answer (ADR-0039). */
    private suspend fun stored(pending: Boolean = false) {
        store.write(StoredSession(sessionId, "access-1", rt1, now + 900, refreshOperationId = if (pending) op else null))
    }

    private fun json(status: Int, body: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/json").setBody(body)

    private fun problem(status: Int, code: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/problem+json").setBody("""{"code":"$code"}""")

    private fun refreshed() = json(200, """{"accessToken":"access-2","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt2"}""")
    private fun noContent() = MockResponse().setResponseCode(204)

    private fun routes() = synchronized(sent) { sent.map { it.route } }

    /**
     * The invariant: every network call started before the deadline and was
     * given no more time than was left in it, so none can run past it. The
     * sign-out started at fake time [startedAt].
     */
    private fun assertNoCallCanPassTheDeadline(startedAt: Long = 0L, budget: Long = BUDGET) {
        synchronized(sent) {
            for (call in sent) {
                assertTrue(
                    call.at + call.timeout <= startedAt + budget,
                    "$call could run until ${call.at + call.timeout} ms, past the deadline at ${startedAt + budget} ms; all calls: $sent",
                )
            }
        }
    }

    /** The settling refresh may use at most [SETTLE] of the budget, as IdentityAuthenticator documents. */
    private fun assertSettleKeptToItsShare(startedAt: Long = 0L) {
        synchronized(sent) {
            for (call in sent.filter { it.route == IdentityRoutes.REFRESH }) {
                assertTrue(
                    call.at + call.timeout <= startedAt + SETTLE,
                    "the settling $call could run until ${call.at + call.timeout} ms, past its share ending at ${startedAt + SETTLE} ms",
                )
            }
        }
    }

    private suspend fun assertSignedOutHere(auth: IdentityAuthenticator, confirmed: Boolean) {
        assertEquals(StoredSessionResult.Absent, store.read(), "the session is still on this phone")
        val cause = if (confirmed) SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE else SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE_UNCONFIRMED
        assertEquals(SessionState.SignedOut(cause), auth.sessionState.value)
        assertEquals(1, hookRuns.get(), "the sign-out hook (Credential Manager) did not run once")
    }

    // -------------------------------------------------------------------------
    // 1-3: settling a pending refresh
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("1. settle within its share: the logout gets exactly what is left of 20 s, proof signing included")
    fun settleWithinBudget() = runBlocking {
        stored(pending = true)
        proofCost = { 1_000L } // every proof takes 1 s to sign
        server.enqueue(refreshed())
        server.enqueue(noContent())
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = true), auth.signOut())
        assertEquals(listOf(IdentityRoutes.REFRESH, IdentityRoutes.LOGOUT), routes())
        assertNoCallCanPassTheDeadline()
        assertSettleKeptToItsShare()
        // The refresh was signed at 0 to 1 s; the logout at 1 to 2 s.
        assertEquals(listOf(SETTLE - 1_000L, BUDGET - 2_000L), sent.map { it.timeout })
        assertSignedOutHere(auth, confirmed = true)
    }

    @Test
    @DisplayName("2. a settling refresh that runs out its whole share: no logout (it could be reuse), signed out here, unconfirmed")
    fun settleUsesItsWholeShare() = runBlocking {
        stored(pending = true)
        timesOut = setOf(IdentityRoutes.REFRESH)
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertEquals(listOf(IdentityRoutes.REFRESH), routes(), "a logout was sent with a possibly superseded token")
        assertNoCallCanPassTheDeadline()
        assertSettleKeptToItsShare()
        assertTrue(clock.get() <= BUDGET, "the sign-out took ${clock.get()} ms")
        assertSignedOutHere(auth, confirmed = false)
    }

    @Test
    @DisplayName("3. the legacy fallback (no ADR-0039 on the server) gets only what is left of settle's share, not a new one")
    fun legacyFallbackSharesTheSettleBudget() = runBlocking {
        stored(pending = true)
        // An old server refuses the operation id as invalid input, after 9 s of
        // the 10 s share. The fallback, without the id, may have only the 1 s
        // left (real time for its exchange, so a slow runner still sends it);
        // the old server refuses that too (nothing rotated).
        var refreshes = 0
        httpCost = { route -> if (route == IdentityRoutes.REFRESH && ++refreshes == 1) 9_000L else 0L }
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse =
                if (request.path == IdentityRoutes.REFRESH) problem(400, "ERR_INVALID_INPUT") else noContent()
        }
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        val refreshCalls = synchronized(sent) { sent.filter { it.route == IdentityRoutes.REFRESH } }
        assertEquals(2, refreshCalls.size, "$refreshCalls")
        assertEquals(SETTLE - 9_000L, refreshCalls[1].timeout, "the fallback must get only what is left of settle's share")
        assertNoCallCanPassTheDeadline()
        assertSettleKeptToItsShare()
        assertEquals(StoredSessionResult.Absent, store.read())
    }

    // -------------------------------------------------------------------------
    // 4: the budget runs out before the logout
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("4. a store read that uses the whole budget: no logout is sent; signed out here, unconfirmed")
    fun logoutSkippedWhenBudgetIsGone() = runBlocking {
        stored()
        blobs.readCost = BUDGET // reading (decrypting) the session took all 20 s
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertEquals(emptyList<String>(), routes(), "a logout was sent after the deadline")
        assertEquals(0, server.requestCount)
        assertEquals(StoredSessionResult.Absent, store.read())
    }

    @Test
    @DisplayName("4c. a slow store read shrinks settle's share: settling gets only what is left of 20 s, then no logout")
    fun slowReadShrinksTheSettleShare() = runBlocking {
        stored(pending = true)
        blobs.readCost = 15_000L // 5 s of the budget is left
        timesOut = setOf(IdentityRoutes.REFRESH)
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertEquals(listOf(5_000L), synchronized(sent) { sent.map { it.timeout } }, "settling must get min(10 s, the 5 s left)")
        assertEquals(listOf(IdentityRoutes.REFRESH), routes())
        assertNoCallCanPassTheDeadline()
    }

    @Test
    @DisplayName("4b. revoke-all with no budget left sends nothing, is Failed, and keeps the session (Q2)")
    fun revokeAllSkippedWhenBudgetIsGone() = runBlocking {
        stored()
        blobs.readCost = BUDGET
        val auth = authenticator()
        assertEquals(RevokeAllOutcome.Failed(IdentityError.Network), auth.signOutEverywhere())
        assertEquals(0, server.requestCount)
        blobs.readCost = 0
        assertTrue(store.read() is StoredSessionResult.Present, "revoke-all removed a session without a confirmation")
        assertEquals(0, hookRuns.get())
    }

    // -------------------------------------------------------------------------
    // 5-6: Play Integrity and proof signing
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("5. Play Integrity slower than settle's share: the refresh is not sent late, no logout; signed out here, unconfirmed")
    fun integritySlowerThanTheBudget() = runBlocking {
        stored(pending = true)
        integrityCost = 15_000L // longer than settle's 10 s
        server.enqueue(refreshed())
        server.enqueue(noContent())
        val auth = authenticator()
        val outcome = auth.signOut()
        assertEquals(1, integrityAsked.get(), "the settling refresh is due an integrity token (first in this process)")
        assertNoCallCanPassTheDeadline()
        assertSettleKeptToItsShare()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), outcome)
        assertEquals(emptyList<String>(), routes(), "a request was sent after the time for it had run out")
        assertSignedOutHere(auth, confirmed = false)
    }

    @Test
    @DisplayName("6. proof signing slower than the time left: the logout is not sent late; signed out here, unconfirmed")
    fun proofSigningSlowerThanTheBudget() = runBlocking {
        stored()
        proofCost = { if (it == IdentityRoutes.LOGOUT) 25_000L else 0L }
        server.enqueue(noContent())
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertNoCallCanPassTheDeadline()
        assertEquals(emptyList<String>(), routes(), "a logout was sent after the deadline")
        assertSignedOutHere(auth, confirmed = false)
    }

    @Test
    @DisplayName("6b. a slow first proof uses the budget: the logout's own timeout is what is left after signing")
    fun proofSigningCountsAgainstTheAttempt() = runBlocking {
        stored()
        proofCost = { 19_500L }
        server.enqueue(noContent())
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = true), auth.signOut())
        assertNoCallCanPassTheDeadline()
        assertEquals(listOf(500L), sent.map { it.timeout })
    }

    // -------------------------------------------------------------------------
    // Real time: a dependency that never returns, a server that never answers
    // -------------------------------------------------------------------------

    @Nested
    @DisplayName("in real time, with a 1 s budget")
    inner class RealTime {
        private val budget = 1_000L

        /** How long the sign-out may take in all: the budget, plus slack for a loaded CI runner. */
        private val limit = budget + 2_500L

        private fun realAuthenticator(proofs: DeviceProofs, integrity: IntegrityTokens = IntegrityTokens { null }): IdentityAuthenticator {
            val http = IdentityClient.defaultHttpClient().newBuilder().readTimeout(15_000, TimeUnit.MILLISECONDS).build()
            val client = IdentityClient(server.ipv4Origin(), proofs, integrity, httpClient = http)
            return IdentityAuthenticator(
                client, store, nowSeconds = { now }, io = Dispatchers.IO,
                onSignedOut = { hookRuns.incrementAndGet() },
                signOutRetry = SignOutRetry(deadlineMillis = budget),
            )
        }

        /** Runs [block], failing (not hanging) after 10 s; its result and how long it took in ms. */
        private fun <T> timed(block: suspend CoroutineScope.() -> T): Pair<T, Long> = assertTimeoutPreemptively(Duration.ofSeconds(10)) {
            runBlocking {
                val begun = System.nanoTime()
                block() to (System.nanoTime() - begun) / 1_000_000
            }
        }

        @Test
        @DisplayName("5r. a Play Integrity call that never returns: the sign-out ends within the budget, nothing sent, unconfirmed")
        fun integrityNeverReturns() {
            runBlocking { stored(pending = true) }
            val auth = realAuthenticator(DeviceProofs { _, _ -> "proof" }, IntegrityTokens { _ -> stuck.await(); "late-token" })
            val (outcome, took) = timed { auth.signOut() }
            assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), outcome)
            assertTrue(took < limit, "the sign-out took $took ms with a $budget ms budget")
            assertEquals(0, server.requestCount, "a request was sent after its time ran out")
            runBlocking { assertEquals(StoredSessionResult.Absent, store.read()) }
        }

        @Test
        @DisplayName("6r. a proof that never finishes signing: the sign-out ends within the budget, nothing sent, unconfirmed")
        fun proofNeverSigns() {
            runBlocking { stored() }
            val auth = realAuthenticator(DeviceProofs { _, _ -> stuck.await(); "late-proof" })
            val (outcome, took) = timed { auth.signOut() }
            assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), outcome)
            assertTrue(took < limit, "the sign-out took $took ms with a $budget ms budget")
            assertEquals(0, server.requestCount)
            runBlocking { assertEquals(StoredSessionResult.Absent, store.read()) }
        }

        @Test
        @DisplayName("7. a server that never answers: the attempt is cut off at the deadline; signed out here, unconfirmed")
        fun serverNeverAnswers() {
            runBlocking { stored() }
            server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE))
            val auth = realAuthenticator(DeviceProofs { _, _ -> "proof" })
            val (outcome, took) = timed { auth.signOut() }
            assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), outcome)
            assertTrue(took < limit, "the sign-out took $took ms with a $budget ms budget")
            assertEquals(1, server.requestCount)
            runBlocking { assertEquals(StoredSessionResult.Absent, store.read()) }
        }

        @Test
        @DisplayName("7b. cancelling the caller during its only attempt: the attempt still ends within the budget and the local session is cleared")
        fun cancelledMidAttempt() {
            runBlocking { stored() }
            val reached = CompletableDeferred<Unit>()
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse {
                    reached.complete(Unit)
                    return MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE)
                }
            }
            val auth = realAuthenticator(DeviceProofs { _, _ -> "proof" })
            val (_, took) = timed {
                val caller = launch(Dispatchers.Default) { auth.signOut() }
                withTimeout(10_000) { reached.await() }
                caller.cancel()
                caller.join()
            }
            assertTrue(took < limit, "a cancelled sign-out held its thread for $took ms with a $budget ms budget")
            runBlocking { assertEquals(StoredSessionResult.Absent, store.read(), "the session survived a sign-out whose attempt was cut off") }
        }
    }

    // -------------------------------------------------------------------------
    // 8-10: cleanup, repetition and honest reporting
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("8. after every attempt timed out, the local session is cleared and the hook runs once")
    fun localCleanupAfterTimeouts() = runBlocking {
        stored()
        timesOut = setOf(IdentityRoutes.LOGOUT)
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        // 20 s used by the first attempt: no time is left for a retry.
        assertEquals(listOf(IdentityRoutes.LOGOUT), routes())
        assertNoCallCanPassTheDeadline()
        assertSignedOutHere(auth, confirmed = false)
    }

    @Test
    @DisplayName("9. signing out again after an unconfirmed sign-out sends nothing: no late retry, no second hook")
    fun repeatedSignOut() = runBlocking {
        stored()
        timesOut = setOf(IdentityRoutes.LOGOUT)
        val auth = authenticator()
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        val before = sent.size
        assertEquals(SignOutOutcome.NotSignedIn, auth.signOut())
        assertEquals(RevokeAllOutcome.NotSignedIn, auth.signOutEverywhere())
        assertEquals(before, sent.size)
        assertEquals(1, hookRuns.get())
    }

    @Test
    @DisplayName("10. confirmed only when identity said so: 204 and an ended session confirm; a timeout, no time left and an unsettled refresh do not")
    fun confirmedOnlyWhenTheServerSaidSo() = runBlocking {
        data class Case(val name: String, val pending: Boolean, val setup: () -> Unit, val confirmed: Boolean)
        val cases = listOf(
            Case("204", false, { server.enqueue(noContent()) }, true),
            Case("401 ended", false, { server.enqueue(problem(401, "ERR_INVALID_TOKEN")) }, true),
            Case("settle finds it ended", true, { server.enqueue(problem(401, "ERR_INVALID_TOKEN")) }, true),
            Case("timed out", false, { timesOut = setOf(IdentityRoutes.LOGOUT) }, false),
            Case("no time left", false, { blobs.readCost = BUDGET }, false),
            Case("settle unresolved", true, { server.enqueue(problem(503, "ERR_TEMPORARILY_UNAVAILABLE")) }, false),
        )
        for (case in cases) {
            timesOut = emptySet()
            blobs.readCost = 0
            clock.set(0)
            hookRuns.set(0)
            stored(case.pending)
            case.setup()
            val auth = authenticator()
            assertEquals(SignOutOutcome.SignedOut(serverConfirmed = case.confirmed), auth.signOut(), case.name)
            blobs.readCost = 0
            assertEquals(StoredSessionResult.Absent, store.read(), case.name)
        }
    }
}
