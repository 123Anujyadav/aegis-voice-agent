package com.callscreen.core.network.identity

import java.net.InetAddress
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * Independent AI review of #329, finding 6: the clock correction (F1) had
 * tests only for refresh and sign-out. Enrolment and Google sign-in go through
 * the same retry, with one difference that matters: each attempt also carries
 * a Play Integrity token bound to its proof (ADR-0031), so a retry must ask
 * for a new one.
 *
 * Resending the same code or Google ID token on the retry is safe only
 * because identity verifies the proof before it spends the code or records
 * the token (`ValidateOtpWithDeviceProofAndIntegrity` and
 * `verifyGoogleCredential` in services/go/identity/internal/app). These tests
 * check the client's side of that contract.
 *
 * Every test runs for both flows. The device clock is a variable and the
 * server's time comes from the Date header, so nothing here depends on
 * timing.
 */
@DisplayName("Identity client: clock correction on enrolment and Google sign-in")
class IdentityClientSignInClockTest {

    private enum class Flow(val route: String) {
        ENROLMENT(IdentityRoutes.ENROLMENT),
        GOOGLE_SIGN_IN(IdentityRoutes.GOOGLE_SIGN_IN),
    }

    private lateinit var server: MockWebServer
    private val device = 1_760_000_000L
    private var clock = ProofClock { device }

    /** Every proof signed, as "proof-<iat>-<n>", and the URL it was signed for. */
    private val signed = mutableListOf<String>()
    private val signedFor = mutableListOf<String>()
    private var proofsBeforeFailure = Int.MAX_VALUE
    private val proofs = DeviceProofs { method, htu ->
        check(signed.size < proofsBeforeFailure) { "keystore unavailable" }
        assertEquals("POST", method)
        signedFor += htu
        "proof-${clock.nowSeconds()}-${signed.size}".also { signed += it }
    }

    /** Every proof an integrity token was asked for. */
    private val integrityFor = mutableListOf<String>()
    private val integrity = IntegrityTokens { proof -> integrityFor += proof; "integrity-for-$proof" }

    private val requestId = "req_" + "a".repeat(64)
    private val code = "123456"
    // A JWS-shaped stand-in, built from its parts: a JWT literal next to
    // "idToken" trips the secret scanner (gitleaks), as in #321.
    private val idToken = listOf("eyJhbGciOiJSUzI1NiJ9", "dG9rZW4tMQ", "c2ln").joinToString(".")
    private val seed = "s".repeat(43)
    private val sessionId = "sess_" + "b".repeat(64)

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    /** A fresh clock and fresh records for each flow, on the same server. */
    private fun reset() {
        clock = ProofClock { device }
        signed.clear()
        signedFor.clear()
        integrityFor.clear()
        proofsBeforeFailure = Int.MAX_VALUE
    }

    private fun client(withClock: Boolean = true) =
        IdentityClient(server.ipv4Origin(), proofs, integrity, proofClock = if (withClock) clock else null)

    private fun IdentityClient.send(flow: Flow): IdentityResult<IssuedTokens> = when (flow) {
        Flow.ENROLMENT -> enrol(requestId, code)
        Flow.GOOGLE_SIGN_IN -> signInWithGoogle(idToken, seed)
    }

    private fun httpDate(epochSeconds: Long): String =
        SimpleDateFormat("EEE, dd MMM yyyy HH:mm:ss 'GMT'", Locale.US).apply { timeZone = TimeZone.getTimeZone("GMT") }
            .format(Date(epochSeconds * 1000))

    private fun problem(status: Int, code: String, serverSeconds: Long? = null) = MockResponse().setResponseCode(status)
        .setHeader("Content-Type", "application/problem+json").setBody("""{"code":"$code"}""")
        .apply { if (serverSeconds != null) setHeader("Date", httpDate(serverSeconds)) }

    private fun refused(serverSeconds: Long?) = problem(400, "ERR_INVALID_DPOP_PROOF", serverSeconds)

    private fun issued() = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json")
        .setBody("""{"accessToken":"a.b.c","tokenType":"DPoP","expiresIn":900,"refreshToken":"${"d".repeat(64)}","sessionId":"$sessionId"}""")

    private fun iatOf(proof: String): Long = proof.split('-')[1].toLong()

    /** The requests this flow sent, in order. */
    private fun taken(n: Int): List<RecordedRequest> = List(n) { server.takeWithin() }

    @Test
    @DisplayName("a phone 10 minutes slow or 15 minutes fast is corrected and retried once, with a fresh proof and a fresh integrity token")
    fun correctedAndRetriedOnce() {
        for (flow in Flow.entries) {
            for (skew in listOf(600L, -900L)) {
                reset()
                val label = "$flow, skew $skew"
                server.enqueue(refused(device + skew))
                server.enqueue(issued())

                val result = client().send(flow)

                assertEquals(sessionId, (result as? IdentityResult.Success)?.value?.sessionId, "$label: $result")
                assertEquals(skew, clock.offsetSeconds, label)
                val (first, retry) = taken(2)
                // The retry is dated by the corrected clock: the server's time.
                assertEquals(listOf(device, device + skew), signed.map(::iatOf), label)
                assertEquals(signed, listOf(first.getHeader("DPoP"), retry.getHeader("DPoP")), label)
                assertNotEquals(first.getHeader("DPoP"), retry.getHeader("DPoP"), "$label: a proof is single-use")
                // Each attempt's integrity token is bound to that attempt's proof.
                assertEquals(signed, integrityFor, label)
                assertEquals("integrity-for-${signed[0]}", first.getHeader("Integrity-Token"), label)
                assertEquals("integrity-for-${signed[1]}", retry.getHeader("Integrity-Token"), label)
                // Same route, same request: the proof was refused before the code or token was used.
                assertEquals(listOf(flow.route, flow.route), listOf(first.path, retry.path), label)
                assertEquals(List(2) { server.ipv4Origin().trimEnd('/') + flow.route }, signedFor, label)
                assertEquals(first.body.readUtf8(), retry.body.readUtf8(), label)
            }
        }
        assertEquals(8, server.requestCount)
    }

    @Test
    @DisplayName("the tolerance and the one-week bound are exact, both ways")
    fun correctionBoundaries() {
        val tolerance = ProofClock.TOLERANCE_SECONDS
        val max = ProofClock.MAX_CORRECTION_SECONDS
        // skew -> whether the client corrects the clock and retries.
        val cases = listOf(tolerance to false, -tolerance to false, tolerance + 1 to true, -(tolerance + 1) to true,
            max to true, -max to true, max + 1 to false, -(max + 1) to false)
        for (flow in Flow.entries) {
            for ((skew, retried) in cases) {
                reset()
                val label = "$flow, skew $skew"
                val before = server.requestCount
                server.enqueue(refused(device + skew))
                if (retried) server.enqueue(issued())

                val result = client().send(flow)

                if (retried) {
                    assertTrue(result is IdentityResult.Success, "$label: $result")
                    assertEquals(skew, clock.offsetSeconds, label)
                    assertEquals(device + skew, iatOf(signed.last()), label)
                } else {
                    assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), result, label)
                    assertEquals(0, clock.offsetSeconds, "$label: the clock was changed")
                }
                assertEquals(before + if (retried) 2 else 1, server.requestCount, label)
                repeat(server.requestCount - before) { server.takeWithin() }
            }
        }
    }

    @Test
    @DisplayName("several corrections: one retry per request, later requests use and update the corrected clock")
    fun severalCorrections() {
        for (flow in Flow.entries) {
            reset()
            // 1. The retry is refused again with yet another time: that refusal is the answer.
            server.enqueue(refused(device + 600))
            server.enqueue(refused(device + 1200))
            assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), client().send(flow), "$flow: retry limit")
            assertEquals(listOf(device, device + 600), signed.map(::iatOf), flow.name)
            assertEquals(600, clock.offsetSeconds, "$flow: a refused retry's Date is not applied")
            taken(2)

            // 2. The next request starts from the corrected clock, and can be corrected again, once.
            server.enqueue(refused(device + 1200))
            server.enqueue(issued())
            assertTrue(client().send(flow) is IdentityResult.Success, flow.name)
            assertEquals(listOf(device + 600, device + 1200), signed.drop(2).map(::iatOf), flow.name)
            assertEquals(1200, clock.offsetSeconds, flow.name)
            taken(2)

            // 3. A refusal while the clock agrees with the server is not a clock problem: no retry.
            server.enqueue(refused(device + 1200 + ProofClock.TOLERANCE_SECONDS))
            assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), client().send(flow), flow.name)
            assertEquals(5, signed.size, "$flow: retried with a clock that was already right")
            taken(1)
        }
        assertEquals(10, server.requestCount)
    }

    @Test
    @DisplayName("a connection lost during the retry is a Network failure, and nothing is sent a third time")
    fun networkFailureDuringTheRetry() {
        for (flow in Flow.entries) {
            reset()
            val before = server.requestCount
            server.enqueue(refused(device + 600))
            server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST))

            assertEquals(IdentityResult.Failure(IdentityError.Network), client().send(flow), flow.name)

            assertEquals(before + 2, server.requestCount, "$flow: resent after the connection dropped")
            assertEquals(2, signed.size, flow.name)
            val (first, retry) = taken(2)
            assertNotEquals(first.getHeader("DPoP"), retry.getHeader("DPoP"), flow.name)
            // The correction itself was right and is kept for the next request.
            assertEquals(600, clock.offsetSeconds, flow.name)
        }
    }

    @Test
    @DisplayName("when the retry is refused for another reason, that reason is the answer")
    fun retryErrorIsPropagated() {
        val answers = mapOf(
            Flow.ENROLMENT to listOf(
                problem(400, "ERR_INVALID_OTP") to IdentityError.InvalidOtp,
                problem(400, "ERR_OTP_EXPIRED") to IdentityError.OtpExpired,
                problem(400, "ERR_INVALID_INTEGRITY_TOKEN") to IdentityError.InvalidIntegrityToken,
                problem(429, "ERR_RATE_LIMITED").setHeader("Retry-After", "30") to IdentityError.RateLimited(30),
                problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
            ),
            Flow.GOOGLE_SIGN_IN to listOf(
                problem(403, "ERR_SIGN_IN_REFUSED") to IdentityError.SignInRefused,
                problem(503, "ERR_SIGN_IN_UNAVAILABLE") to IdentityError.SignInUnavailable,
                problem(400, "ERR_INVALID_INTEGRITY_TOKEN") to IdentityError.InvalidIntegrityToken,
                problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
            ),
        )
        for ((flow, cases) in answers) {
            for ((response, error) in cases) {
                reset()
                val before = server.requestCount
                server.enqueue(refused(device + 600))
                server.enqueue(response)
                assertEquals(IdentityResult.Failure(error), client().send(flow), "$flow -> $error")
                assertEquals(before + 2, server.requestCount, "$flow -> $error")
                taken(2)
            }
        }
    }

    @Test
    @DisplayName("a retry proof that cannot be signed sends nothing more, and the refusal is the answer")
    fun unsignableRetryProof() {
        for (flow in Flow.entries) {
            reset()
            proofsBeforeFailure = 1
            val before = server.requestCount
            server.enqueue(refused(device + 600))

            assertEquals(IdentityResult.Failure(IdentityError.InvalidDeviceProof), client().send(flow), flow.name)

            assertEquals(before + 1, server.requestCount, flow.name)
            assertEquals(1, integrityFor.size, "$flow: an integrity token was asked for a request never sent")
            taken(1)
        }
    }

    @Test
    @DisplayName("other refusals, a missing or unreadable Date, or no proof clock: no correction and no retry")
    fun noRetryWithoutAUsefulCorrection() {
        val otherRefusals = mapOf(
            Flow.ENROLMENT to problem(400, "ERR_INVALID_OTP", device + 600),
            Flow.GOOGLE_SIGN_IN to problem(403, "ERR_SIGN_IN_REFUSED", device + 600),
        )
        for (flow in Flow.entries) {
            val cases = listOf(
                Triple("another refusal with a skewed Date", otherRefusals.getValue(flow), true),
                Triple("rate limited with a skewed Date", problem(429, "ERR_RATE_LIMITED", device + 600), true),
                Triple("no Date header", refused(null), true),
                Triple("an unreadable Date header", refused(null).setHeader("Date", "not a date"), true),
                Triple("no proof clock", refused(device + 600), false),
            )
            for ((label, response, withClock) in cases) {
                reset()
                val before = server.requestCount
                server.enqueue(response)
                val result = client(withClock).send(flow)
                assertTrue(result is IdentityResult.Failure, "$flow, $label: $result")
                assertEquals(before + 1, server.requestCount, "$flow, $label: retried")
                assertEquals(0, clock.offsetSeconds, "$flow, $label: the clock was changed")
                assertNull(signed.getOrNull(1), "$flow, $label: a second proof was signed")
                taken(1)
            }
        }
    }
}
