package com.callscreen.core.auth

import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import java.net.InetAddress
import java.util.Collections
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.runBlocking
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * Logout and revoke-all through the authenticator (OD-14 option B; owner
 * decisions Q2, Q3 and the A2 retry policy): the real IdentityClient against
 * a local fake of identity, with the retry clock and sleep injected so no test
 * waits in real time.
 */
@DisplayName("Sign-out orchestration")
class SignOutAuthenticatorTest {

    private lateinit var server: MockWebServer
    private val blobs = TestBlobs()
    private val store = EncryptedSessionStore(TestSessionKey(), blobs)
    private var now = 1_760_000_000L

    private val requestId = "req_" + "a".repeat(64)
    private val sessionId = "sess_" + "b".repeat(64)
    private val rt1 = "1".repeat(64)
    private val rt2 = "2".repeat(64)

    /** Every proof the device signed, numbered, so each attempt's own proof is visible. */
    private val proofCount = AtomicInteger()
    private var onProof: () -> Unit = {}

    /** The retry clock and the waits, in place of real time. */
    private var clock = 0L
    private val waits = Collections.synchronizedList(mutableListOf<Long>())
    private val hookRuns = AtomicInteger()

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun authenticator(hook: suspend () -> Unit = { hookRuns.incrementAndGet() }): IdentityAuthenticator {
        val http = IdentityClient.defaultHttpClient().newBuilder().readTimeout(500, TimeUnit.MILLISECONDS).build()
        val proofs = DeviceProofs { _, _ ->
            onProof()
            "proof-${proofCount.incrementAndGet()}"
        }
        val client = IdentityClient(server.url("/").toString(), proofs, httpClient = http)
        return IdentityAuthenticator(
            client,
            store,
            nowSeconds = { now },
            io = Dispatchers.IO,
            onSignedOut = hook,
            sleep = { waits += it; clock += it },
            elapsedMillis = { clock },
        )
    }

    private fun json(status: Int, body: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/json").setBody(body)

    private fun problem(status: Int, code: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/problem+json").setBody("""{"code":"$code"}""")

    private fun noContent() = MockResponse().setResponseCode(204)
    private fun dropped() = MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST)

    /** An authenticator with a stored session; the enrolment request is already taken. */
    private suspend fun signedIn(hook: suspend () -> Unit = { hookRuns.incrementAndGet() }): IdentityAuthenticator {
        server.enqueue(
            json(200, """{"accessToken":"access-1","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt1","sessionId":"$sessionId"}"""),
        )
        val auth = authenticator(hook)
        assertEquals(EnrolOutcome.Enrolled, auth.enrol(requestId, "123456"))
        server.takeRequest()
        return auth
    }

    /** The paths and bodies of the next [n] requests. */
    private fun taken(n: Int) = (1..n).map { server.takeRequest().let { r -> r.path to r.body.readUtf8() } }

    private val presented = """{"sessionId":"$sessionId","refreshToken":"$rt1"}"""

    // -------------------------------------------------------------------------
    // Logout: always signed out locally; confirmed only by the server (Q2)
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("logout: the server's 204 is confirmed; the session is removed, the hook runs, the device key is kept")
    fun logoutConfirmed() = runBlocking {
        val auth = signedIn()
        server.enqueue(noContent())
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = true), auth.signOut())
        assertEquals(listOf("/v1/session/logout" to presented), taken(1))
        assertEquals(StoredSessionResult.Absent, store.read())
        assertEquals(SessionState.SignedOut(SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE), auth.sessionState.value)
        assertEquals(1, hookRuns.get())
        assertTrue(waits.isEmpty())
    }

    @Test
    @DisplayName("logout offline: 3 attempts, 1 s then 2 s apart, each with its own proof and the same token; then signed out locally, unconfirmed")
    fun logoutOffline() = runBlocking {
        val auth = signedIn()
        val proofsBefore = proofCount.get()
        repeat(3) { server.enqueue(dropped()) }
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertEquals(List(3) { "/v1/session/logout" to presented }, taken(3))
        assertEquals(3, proofCount.get() - proofsBefore, "each attempt must sign its own proof")
        assertEquals(listOf(1_000L, 2_000L), waits)
        assertEquals(StoredSessionResult.Absent, store.read(), "offline, the phone is still signed out (Q2)")
        assertEquals(1, hookRuns.get())
    }

    @Test
    @DisplayName("logout retries only what may pass: 503 and a 5xx are retried; 401 confirms; a refused proof does not retry")
    fun logoutRetryRules() = runBlocking {
        val cases = listOf(
            listOf(problem(503, "ERR_TEMPORARILY_UNAVAILABLE"), noContent()) to SignOutOutcome.SignedOut(true),
            listOf(MockResponse().setResponseCode(502).setHeader("Content-Type", "text/html").setBody("<html/>"), noContent()) to
                SignOutOutcome.SignedOut(true),
            listOf(problem(401, "ERR_INVALID_TOKEN")) to SignOutOutcome.SignedOut(true),
            listOf(problem(400, "ERR_INVALID_DPOP_PROOF")) to SignOutOutcome.SignedOut(false),
            listOf(problem(400, "ERR_INVALID_INPUT")) to SignOutOutcome.SignedOut(false),
        )
        for ((responses, outcome) in cases) {
            val auth = signedIn()
            waits.clear()
            responses.forEach(server::enqueue)
            assertEquals(outcome, auth.signOut(), "$responses")
            assertEquals(responses.size, taken(responses.size).size)
            assertEquals(List(responses.size - 1) { 1_000L * (it + 1) }, waits, "$responses")
            assertEquals(StoredSessionResult.Absent, store.read())
        }
    }

    @Test
    @DisplayName("no attempt starts after the deadline: a slow first attempt is not retried")
    fun logoutDeadline() = runBlocking {
        val auth = signedIn()
        onProof = { clock += 19_500 } // the first attempt "takes" 19.5 s: 19.5 + 1 s of backoff passes 20 s
        server.enqueue(dropped())
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = false), auth.signOut())
        assertEquals(1, taken(1).size)
        assertTrue(waits.isEmpty(), "$waits")
        assertEquals(StoredSessionResult.Absent, store.read())
    }

    @Test
    @DisplayName("with no session nothing is sent and the hook does not run")
    fun logoutNotSignedIn() = runBlocking {
        val auth = authenticator()
        assertEquals(SignOutOutcome.NotSignedIn, auth.signOut())
        assertEquals(RevokeAllOutcome.NotSignedIn, auth.signOutEverywhere())
        assertEquals(0, server.requestCount)
        assertEquals(0, hookRuns.get())
    }

    @Test
    @DisplayName("a failing hook changes nothing: the phone is signed out")
    fun failingHook() = runBlocking {
        val auth = signedIn(hook = { error("credential state unavailable") })
        server.enqueue(noContent())
        assertEquals(SignOutOutcome.SignedOut(serverConfirmed = true), auth.signOut())
        assertEquals(StoredSessionResult.Absent, store.read())
    }

    // -------------------------------------------------------------------------
    // Revoke-all: success only when the server confirms (Q2)
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("revoke-all: the server's 204 signs this phone out everywhere and runs the hook")
    fun revokeAllConfirmed() = runBlocking {
        val auth = signedIn()
        server.enqueue(noContent())
        assertEquals(RevokeAllOutcome.SignedOutEverywhere, auth.signOutEverywhere())
        assertEquals(listOf("/v1/session/revoke-all" to presented), taken(1))
        assertEquals(StoredSessionResult.Absent, store.read())
        assertEquals(SessionState.SignedOut(SessionEndCause.SIGNED_OUT_EVERYWHERE), auth.sessionState.value)
        assertEquals(1, hookRuns.get())
    }

    @Test
    @DisplayName("revoke-all offline: 3 attempts, then Failed; the session is KEPT and nothing claims success")
    fun revokeAllOffline() = runBlocking {
        val auth = signedIn()
        repeat(3) { server.enqueue(dropped()) }
        assertEquals(RevokeAllOutcome.Failed(IdentityError.Network), auth.signOutEverywhere())
        assertEquals(List(3) { "/v1/session/revoke-all" to presented }, taken(3))
        assertEquals(listOf(1_000L, 2_000L), waits)
        assertTrue(store.read() is StoredSessionResult.Present, "the session was removed")
        assertEquals(SessionState.SignedIn, auth.sessionState.value)
        assertEquals(0, hookRuns.get())
        assertTrue(auth.accessToken() is AuthState.Authenticated)
    }

    @Test
    @DisplayName("revoke-all: 503 then 204 succeeds; 401 is SessionEnded (cleared, others unknown); a refused proof keeps the session")
    fun revokeAllOutcomes() = runBlocking {
        val retried = signedIn()
        server.enqueue(problem(503, "ERR_TEMPORARILY_UNAVAILABLE"))
        server.enqueue(noContent())
        assertEquals(RevokeAllOutcome.SignedOutEverywhere, retried.signOutEverywhere())
        assertEquals(2, taken(2).size)

        val ended = signedIn()
        server.enqueue(problem(401, "ERR_INVALID_TOKEN"))
        assertEquals(RevokeAllOutcome.SessionEnded, ended.signOutEverywhere())
        taken(1)
        assertEquals(StoredSessionResult.Absent, store.read())
        assertEquals(SessionState.SignedOut(SessionEndCause.SESSION_ENDED), ended.sessionState.value)

        val refused = signedIn()
        hookRuns.set(0)
        server.enqueue(problem(400, "ERR_INVALID_DPOP_PROOF"))
        assertEquals(RevokeAllOutcome.Failed(IdentityError.InvalidDeviceProof), refused.signOutEverywhere())
        assertEquals(1, taken(1).size, "a refused proof was retried")
        assertTrue(store.read() is StoredSessionResult.Present)
        assertEquals(0, hookRuns.get())
    }

    // -------------------------------------------------------------------------
    // The refresh lock
    // -------------------------------------------------------------------------

    @Test
    @DisplayName("logout and revoke-all share refresh's lock: they never present a refresh token a concurrent refresh spent")
    fun serialisedWithRefresh() = runBlocking {
        for (route in listOf("/v1/session/logout", "/v1/session/revoke-all")) {
            val auth = signedIn()
            now += 10_000 // the access token is due for refresh
            server.dispatcher = object : Dispatcher() {
                override fun dispatch(request: RecordedRequest): MockResponse = if (request.path == "/v1/token/refresh") {
                    json(200, """{"accessToken":"access-2","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt2"}""")
                } else {
                    noContent()
                }
            }
            val refresh = async(Dispatchers.Default) { auth.accessToken() }
            val signOut = async(Dispatchers.Default) {
                if (route == "/v1/session/logout") auth.signOut() else auth.signOutEverywhere()
            }
            refresh.await()
            signOut.await()
            // The enrolment was already taken by signedIn(); the rest are this round's.
            val sent = (1 until server.requestCount).map { server.takeRequest() }
            val signOutBody = sent.single { it.path == route }.body.readUtf8()
            // Refresh first: the sign-out presents the rotated token. Sign-out first: refresh finds no session.
            val expected = if (sent.any { it.path == "/v1/token/refresh" }) rt2 else rt1
            assertTrue(signOutBody.contains(expected), signOutBody)
            server.shutdown()
            server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
        }
    }

    @Test
    @DisplayName("two concurrent logouts send ONE request: the second finds no session")
    fun concurrentLogouts() = runBlocking {
        val auth = signedIn()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse = noContent()
        }
        val outcomes = (1..2).map { async(Dispatchers.Default) { auth.signOut() } }.awaitAll()
        assertEquals(
            setOf(SignOutOutcome.SignedOut(serverConfirmed = true), SignOutOutcome.NotSignedIn),
            outcomes.toSet(),
        )
        assertEquals(2, server.requestCount, "the enrolment and exactly one logout")
        assertEquals(1, hookRuns.get())
    }
}
