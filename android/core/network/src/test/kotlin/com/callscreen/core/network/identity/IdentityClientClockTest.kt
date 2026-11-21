package com.callscreen.core.network.identity

import java.net.InetAddress
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * F1 (owner decision of 2026-11-20, "address clock skew safely"): a proof
 * identity refuses while its Date header shows the phone's clock is off is
 * retried ONCE, with a fresh proof dated by the corrected clock; and ADR-0039's
 * refresh operation id on the wire.
 */
@DisplayName("Identity client: proof clock and refresh operations")
class IdentityClientClockTest {

    private lateinit var server: MockWebServer
    private var device = 1_760_000_000L
    private val clock = ProofClock { device }

    /** Each proof records the iat it would carry. */
    private val iats = mutableListOf<Long>()
    private val proofs = DeviceProofs { _, _ -> clock.nowSeconds().also { iats += it }.let { "proof-$it" } }

    private val sessionId = "sess_" + "b".repeat(64)
    private val refreshToken = "c".repeat(64)
    private val refreshed = """{"accessToken":"a.b.c","tokenType":"DPoP","expiresIn":900,"refreshToken":"${"d".repeat(64)}"}"""

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun client(withClock: Boolean = true) =
        IdentityClient(server.url("/").toString(), proofs, proofClock = if (withClock) clock else null)

    private fun httpDate(epochSeconds: Long): String =
        SimpleDateFormat("EEE, dd MMM yyyy HH:mm:ss 'GMT'", Locale.US).apply { timeZone = TimeZone.getTimeZone("GMT") }
            .format(Date(epochSeconds * 1000))

    private fun refused(serverSeconds: Long?) = MockResponse().setResponseCode(400)
        .setHeader("Content-Type", "application/problem+json").setBody("""{"code":"ERR_INVALID_DPOP_PROOF"}""")
        .apply { if (serverSeconds != null) setHeader("Date", httpDate(serverSeconds)) }

    private fun ok(body: String) = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json").setBody(body)

    @Test
    @DisplayName("a phone 10 minutes slow is corrected from the refusal's Date and the refresh retried once, with a fresh proof")
    fun skewedClockIsCorrectedAndRetriedOnce() {
        val server0 = device + 600
        server.enqueue(refused(server0))
        server.enqueue(ok(refreshed))
        val result = client().refresh(sessionId, refreshToken)
        assertTrue(result is IdentityResult.Success, "$result")
        assertEquals(listOf(device, server0), iats, "the retry must carry a fresh proof dated by server time")
        assertEquals(600, clock.offsetSeconds)
        assertEquals(2, server.requestCount)
        assertEquals("proof-$device", server.takeRequest().getHeader("DPoP"))
        assertEquals("proof-$server0", server.takeRequest().getHeader("DPoP"))
    }

    @Test
    @DisplayName("a refusal with the clock already right, no Date, an absurd Date, or no clock configured is not retried")
    fun noRetryWithoutAUsefulCorrection() {
        for ((label, response, withClock) in listOf(
            Triple("clock within tolerance", refused(device + 10), true),
            Triple("no Date header", refused(null), true),
            Triple("a Date years away", refused(device + 3L * 365 * 24 * 3600), true),
            Triple("no proof clock", refused(device + 600), false),
        )) {
            val before = server.requestCount
            server.enqueue(response)
            val result = client(withClock).refresh(sessionId, refreshToken)
            assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), result, label)
            assertEquals(before + 1, server.requestCount, "$label: retried")
            assertEquals(0, clock.offsetSeconds, label)
        }
    }

    @Test
    @DisplayName("a second refusal after the correction is the answer: one retry at most")
    fun atMostOneRetry() {
        server.enqueue(refused(device + 600))
        server.enqueue(refused(device + 600))
        assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), client().refresh(sessionId, refreshToken))
        assertEquals(2, server.requestCount)
    }

    @Test
    @DisplayName("a timeout-bounded sign-out learns the correction but leaves the retry to its caller")
    fun boundedSignOutLearnsOnly() {
        server.enqueue(refused(device - 900))
        assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), client().logout(sessionId, refreshToken, 5_000))
        assertEquals(1, server.requestCount)
        assertEquals(-900, clock.offsetSeconds)
        server.enqueue(MockResponse().setResponseCode(204))
        assertTrue(client().logout(sessionId, refreshToken, 5_000) is IdentityResult.Success)
        assertEquals(device - 900, iats.last(), "the caller's next attempt is dated by the corrected clock")
    }

    @Test
    @DisplayName("other refusals never touch the clock")
    fun otherRefusalsIgnored() {
        server.enqueue(
            MockResponse().setResponseCode(401).setHeader("Content-Type", "application/problem+json")
                .setHeader("Date", httpDate(device + 600)).setBody("""{"code":"ERR_INVALID_TOKEN"}"""),
        )
        assertEquals(IdentityResult.Failure(IdentityError.SessionEnded), client().refresh(sessionId, refreshToken))
        assertEquals(0, clock.offsetSeconds)
        assertEquals(1, server.requestCount)
    }

    @Test
    @DisplayName("ADR-0039: the operation id is sent when given, omitted when not, and a malformed one sends nothing")
    fun refreshOperationIdOnTheWire() {
        val op = "0123456789abcdef0123456789abcdef"
        server.enqueue(ok(refreshed))
        assertTrue(client().refresh(sessionId, refreshToken, op) is IdentityResult.Success)
        assertEquals("""{"sessionId":"$sessionId","refreshToken":"$refreshToken","operationId":"$op"}""", server.takeRequest().body.readUtf8())
        server.enqueue(ok(refreshed))
        assertTrue(client().refresh(sessionId, refreshToken) is IdentityResult.Success)
        assertEquals("""{"sessionId":"$sessionId","refreshToken":"$refreshToken"}""", server.takeRequest().body.readUtf8())
        for (bad in listOf("", "0123", op.uppercase(), op + "0", "g" + op.drop(1))) {
            assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), client().refresh(sessionId, refreshToken, bad), bad)
        }
        assertEquals(2, server.requestCount)
    }

    @Test
    @DisplayName("ProofClock: tolerance, bound, and correction both ways")
    fun proofClockRules() {
        val c = ProofClock { device }
        assertFalse(c.correct(device + ProofClock.TOLERANCE_SECONDS))
        assertTrue(c.correct(device + ProofClock.TOLERANCE_SECONDS + 1))
        assertEquals(device + ProofClock.TOLERANCE_SECONDS + 1, c.nowSeconds())
        assertTrue(c.correct(device - 3600))
        assertEquals(-3600, c.offsetSeconds)
        assertFalse(c.correct(device + ProofClock.MAX_CORRECTION_SECONDS + 1))
        assertEquals(-3600, c.offsetSeconds)
    }
}
