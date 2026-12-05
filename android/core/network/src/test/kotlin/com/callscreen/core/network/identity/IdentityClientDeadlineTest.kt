package com.callscreen.core.network.identity

import java.net.InetAddress
import java.text.SimpleDateFormat
import java.util.Collections
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicLong
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertTimeoutPreemptively

/**
 * OD-12 Android finding 5, at the client: a call given a timeout is bounded
 * end to end. Its proof, its Play Integrity token and the clock-correction
 * retry come out of the same time as the exchange; nothing is sent once it is
 * spent; and a call without a timeout is unchanged.
 *
 * The fake clock ([clock]) is the client's elapsedMillis; each fake dependency
 * "takes" a scripted number of ms of it. Each request's whole-call timeout is
 * recorded by an interceptor.
 */
@DisplayName("Identity client: a bounded call's deadline covers everything it does")
class IdentityClientDeadlineTest {

    private lateinit var server: MockWebServer
    private val clock = AtomicLong(0)
    private var device = 1_760_000_000L
    private val proofClock = ProofClock { device }

    private val sessionId = "sess_" + "b".repeat(64)
    private val refreshToken = "c".repeat(64)
    private val refreshed = """{"accessToken":"a.b.c","tokenType":"DPoP","expiresIn":900,"refreshToken":"${"d".repeat(64)}"}"""

    /** The ms each proof "takes", in order (the last repeats); and the threads they were signed on. */
    private var proofCosts = listOf(0L)
    private val signed = Collections.synchronizedList(mutableListOf<String>())
    private var integrityCost = 0L
    private val integrityThreads = Collections.synchronizedList(mutableListOf<String>())
    private val timeouts = Collections.synchronizedList(mutableListOf<Long>())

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

    private val proofs = DeviceProofs { _, _ ->
        val n = signed.size
        clock.addAndGet(proofCosts[minOf(n, proofCosts.lastIndex)])
        signed += Thread.currentThread().name
        "proof-${proofClock.nowSeconds()}-$n"
    }

    private val integrity = IntegrityTokens { _ ->
        integrityThreads += Thread.currentThread().name
        clock.addAndGet(integrityCost)
        "integrity-token"
    }

    private fun client(withProofClock: Boolean = false, proofs: DeviceProofs = this.proofs): IdentityClient {
        val http = IdentityClient.defaultHttpClient().newBuilder()
            .readTimeout(15, TimeUnit.SECONDS)
            .addInterceptor { chain ->
                timeouts += chain.call().timeout().timeoutNanos() / 1_000_000
                chain.proceed(chain.request())
            }
            .build()
        return IdentityClient(
            server.ipv4Origin(), proofs, integrity, httpClient = http,
            proofClock = if (withProofClock) proofClock else null,
            elapsedMillis = { clock.get() },
        )
    }

    private fun ok(body: String) = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json").setBody(body)

    private fun httpDate(epochSeconds: Long): String =
        SimpleDateFormat("EEE, dd MMM yyyy HH:mm:ss 'GMT'", Locale.US).apply { timeZone = TimeZone.getTimeZone("GMT") }
            .format(Date(epochSeconds * 1000))

    private fun refusedProof(serverSeconds: Long) = MockResponse().setResponseCode(400)
        .setHeader("Content-Type", "application/problem+json").setBody("""{"code":"ERR_INVALID_DPOP_PROOF"}""")
        .setHeader("Date", httpDate(serverSeconds))

    @Test
    @DisplayName("the exchange gets what is left after signing and the integrity token")
    fun exchangeGetsTheRest() {
        proofCosts = listOf(1_500L)
        integrityCost = 2_500L
        server.enqueue(ok(refreshed))
        val result = client().refresh(sessionId, refreshToken, timeoutMillis = 10_000)
        assertTrue(result is IdentityResult.Success, "$result")
        assertEquals(listOf(6_000L), timeouts.toList(), "10 s less 1.5 s signing and 2.5 s for the integrity token")
        assertEquals("integrity-token", server.takeWithin().getHeader("Integrity-Token"))
    }

    @Test
    @DisplayName("signing that uses all the time sends nothing: no answer in time (Network), not a key failure")
    fun signingUsesAllTheTime() {
        proofCosts = listOf(10_000L)
        server.enqueue(ok(refreshed))
        assertEquals(IdentityResult.Failure(IdentityError.Network), client().logout(sessionId, refreshToken, timeoutMillis = 10_000))
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("an integrity token that uses all the time sends nothing")
    fun integrityUsesAllTheTime() {
        integrityCost = 10_000L
        server.enqueue(ok(refreshed))
        assertEquals(IdentityResult.Failure(IdentityError.Network), client().refresh(sessionId, refreshToken, timeoutMillis = 10_000))
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("a key that cannot sign is still DeviceProofUnavailable within a deadline, not a timeout")
    fun keyFailureIsNotATimeout() {
        val failing = DeviceProofs { _, _ -> throw java.security.ProviderException("keystore unavailable") }
        assertEquals(
            IdentityResult.Failure(IdentityError.DeviceProofUnavailable),
            client(proofs = failing).logout(sessionId, refreshToken, timeoutMillis = 10_000),
        )
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("the clock-correction retry signs within what is left: with none left after signing, the first answer stands")
    fun clockRetryWithinTheDeadline() {
        // The first proof takes 1 s; the refusal shows the phone 10 minutes
        // slow; signing the retry takes the remaining 9 s, so it is not sent.
        proofCosts = listOf(1_000L, 9_000L)
        server.enqueue(refusedProof(device + 600))
        server.enqueue(ok(refreshed))
        val result = client(withProofClock = true).logout(sessionId, refreshToken, timeoutMillis = 10_000)
        assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), result)
        assertEquals(1, server.requestCount, "a retry was sent after its time had run out")
        assertEquals(listOf(9_000L), timeouts.toList())
    }

    @Test
    @DisplayName("the clock-correction retry, signed in time, gets only what is left of the same deadline")
    fun clockRetryGetsTheRest() {
        proofCosts = listOf(1_000L, 2_000L)
        server.enqueue(refusedProof(device + 600))
        server.enqueue(MockResponse().setResponseCode(204))
        val result = client(withProofClock = true).logout(sessionId, refreshToken, timeoutMillis = 10_000)
        assertEquals(IdentityResult.Success(Unit), result)
        assertEquals(listOf(9_000L, 7_000L), timeouts.toList())
    }

    @Test
    @DisplayName("a huge timeout saturates instead of overflowing into the past: the call is sent, under the client's own cap")
    fun hugeTimeoutSaturates() {
        clock.set(1_000L)
        server.enqueue(MockResponse().setResponseCode(204))
        assertEquals(IdentityResult.Success(Unit), client().logout(sessionId, refreshToken, timeoutMillis = Long.MAX_VALUE))
        assertEquals(1, server.requestCount)
        assertEquals(listOf(30_000L), timeouts.toList(), "the client's own 30 s call timeout still applies")
    }

    @Test
    @DisplayName("a proof that finishes after its time is never sent")
    fun lateProofIsNeverSent() {
        val done = CountDownLatch(1)
        val slow = DeviceProofs { _, _ ->
            try {
                stuck.await()
                "late-proof"
            } finally {
                done.countDown()
            }
        }
        // Real time here: the fake clock does not move, so only the real wait can end it.
        val realClient = IdentityClient(server.ipv4Origin(), slow)
        val result = assertTimeoutPreemptively(java.time.Duration.ofSeconds(10)) {
            realClient.logout(sessionId, refreshToken, timeoutMillis = 300)
        }
        assertEquals(IdentityResult.Failure(IdentityError.Network), result)
        // The abandoned signing was interrupted (or is released now); either way it ends, and nothing is sent.
        stuck.countDown()
        assertTrue(done.await(10, TimeUnit.SECONDS), "the abandoned signing never ended")
        assertNull(server.takeRequest(200, TimeUnit.MILLISECONDS), "the late proof was sent")
    }

    @Test
    @DisplayName("a call without a timeout is unchanged: signed and given its token on the caller's thread, however long they take")
    fun unboundedCallUnchanged() {
        proofCosts = listOf(60_000L)
        integrityCost = 60_000L
        server.enqueue(ok(refreshed))
        val caller = Thread.currentThread().name
        val result = client().refresh(sessionId, refreshToken)
        assertTrue(result is IdentityResult.Success, "$result")
        assertEquals(listOf(caller), signed.toList())
        assertEquals(listOf(caller), integrityThreads.toList())
        assertEquals(1, server.requestCount)
    }
}
