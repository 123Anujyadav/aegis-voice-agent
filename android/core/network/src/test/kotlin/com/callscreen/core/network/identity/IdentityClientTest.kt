package com.callscreen.core.network.identity

import java.net.InetAddress
import java.util.concurrent.TimeUnit
import okhttp3.Dns
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test
import org.junit.jupiter.api.assertThrows

/**
 * The client against a local fake of identity's HTTP API. Nothing here
 * reaches a real server; the request and response shapes are the ones
 * services/go/identity/internal/httpapi documents.
 */
@DisplayName("Identity HTTP client")
class IdentityClientTest {

    private lateinit var server: MockWebServer
    private val proofs = mutableListOf<Pair<String, String>>()
    private val proofSource = DeviceProofs { method, htu -> proofs += method to htu; "proof-${proofs.size}" }

    private val requestId = "req_" + "a".repeat(64)
    private val sessionId = "sess_" + "b".repeat(64)
    private val refreshToken = "c".repeat(64)

    @BeforeEach
    fun start() {
        server = MockWebServer()
        server.start(InetAddress.getByName("127.0.0.1"), 0)
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun origin() = server.ipv4Origin().trimEnd('/')

    private fun client(integrity: IntegrityTokens = IntegrityTokens { null }, http: OkHttpClient = IdentityClient.defaultHttpClient()) =
        IdentityClient(origin(), proofSource, integrity, http)

    private fun json(status: Int, body: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/json").setBody(body)

    private fun problem(status: Int, code: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/problem+json")
            .setBody("""{"type":"https://api.aegisai.in/errors/$code","title":"t","status":$status,"detail":"d","code":"$code"}""")

    private val enrolled =
        """{"accessToken":"eyJ.access.token","tokenType":"DPoP","expiresIn":900,"refreshToken":"$refreshToken","sessionId":"$sessionId"}"""

    @Test
    @DisplayName("requestOtp sends the documented body, no proof, and maps the 202")
    fun requestOtp() {
        server.enqueue(json(202, """{"requestId":"$requestId","expiresInSeconds":300}"""))
        val result = client().requestOtp("+919876543210")
        assertEquals(IdentityResult.Success(OtpChallenge(requestId, 300)), result)
        val sent = server.takeWithin()
        assertEquals("POST", sent.method)
        assertEquals("/v1/otp/request", sent.path)
        assertEquals("""{"msisdn":"+919876543210"}""", sent.body.readUtf8())
        assertTrue(sent.getHeader("Content-Type")!!.startsWith("application/json"))
        assertNull(sent.getHeader("DPoP"))
        assertTrue(proofs.isEmpty())
    }

    @Test
    @DisplayName("enrol signs a proof for POST and the route's URL, and sends it with the integrity token bound to it")
    fun enrolWithIntegrity() {
        server.enqueue(json(200, enrolled))
        var boundTo: String? = null
        val result = client(integrity = { proof -> boundTo = proof; "integrity-token" }).enrol(requestId, "123456")
        val tokens = (result as IdentityResult.Success).value
        assertEquals("eyJ.access.token", tokens.accessToken)
        assertEquals(refreshToken, tokens.refreshToken)
        assertEquals(900L, tokens.expiresInSeconds)
        assertEquals(sessionId, tokens.sessionId)

        val sent = server.takeWithin()
        assertEquals("/v1/otp/validate", sent.path)
        assertEquals(listOf("POST" to origin() + "/v1/otp/validate"), proofs)
        assertEquals("proof-1", sent.getHeader("DPoP"))
        assertEquals("proof-1", boundTo, "the integrity token must be bound to the proof sent")
        assertEquals("integrity-token", sent.getHeader("Integrity-Token"))
        assertEquals("""{"requestId":"$requestId","code":"123456"}""", sent.body.readUtf8())
    }

    @Test
    @DisplayName("without an integrity token, no Integrity-Token header is sent")
    fun enrolWithoutIntegrity() {
        server.enqueue(json(200, enrolled))
        client().enrol(requestId, "123456")
        assertNull(server.takeWithin().getHeader("Integrity-Token"))
    }

    private val refreshed = """{"accessToken":"a.b.c","tokenType":"DPoP","expiresIn":900,"refreshToken":"${"d".repeat(64)}"}"""

    /** One refresh through [client]; the Integrity-Token header it sent, if any. */
    private fun refreshSends(client: IdentityClient): String? {
        server.enqueue(json(200, refreshed))
        client.refresh(sessionId, refreshToken)
        return server.takeWithin().getHeader("Integrity-Token")
    }

    @Test
    @DisplayName("on refresh an integrity token is requested at most once every 6 hours; at enrolment always (ADR-0031 D31.4)")
    fun refreshIntegrityInterval() {
        var now = 1_760_000_000L
        var asked = 0
        val client = IdentityClient(origin(), proofSource, { asked++; "integrity-token" }, nowSeconds = { now })

        assertEquals("integrity-token", refreshSends(client), "the first refresh in a process is due")
        now += 15 * 60
        assertNull(refreshSends(client), "15 minutes later: not due")
        now += IdentityClient.REFRESH_INTEGRITY_INTERVAL_SECONDS - 15 * 60 - 1
        assertNull(refreshSends(client), "one second short of 6 hours: not due")
        now += 1
        assertEquals("integrity-token", refreshSends(client), "6 hours after the last request: due")
        assertEquals(2, asked)

        // Enrolment always asks, and restarts the interval.
        now += 60
        server.enqueue(json(200, enrolled))
        client.enrol(requestId, "123456")
        assertEquals("integrity-token", server.takeWithin().getHeader("Integrity-Token"))
        now += 60
        assertNull(refreshSends(client), "a minute after enrolment: not due")
        assertEquals(3, asked)
    }

    @Test
    @DisplayName("a failed acquisition still counts, so a device without tokens does not ask Google on every refresh")
    fun failedIntegrityAttemptCounts() {
        var now = 1_760_000_000L
        var asked = 0
        val client = IdentityClient(origin(), proofSource, { asked++; null }, nowSeconds = { now })
        assertNull(refreshSends(client))
        now += 15 * 60
        assertNull(refreshSends(client))
        assertEquals(1, asked, "Google was asked again within the interval")
    }

    @Test
    @DisplayName("a clock that went backwards makes the token due rather than suppressing it")
    fun clockGoingBackwardsIsDue() {
        var now = 1_760_000_000L
        val client = IdentityClient(origin(), proofSource, { "integrity-token" }, nowSeconds = { now })
        assertEquals("integrity-token", refreshSends(client))
        now -= 60
        assertEquals("integrity-token", refreshSends(client))
    }

    @Test
    @DisplayName("refresh sends the session and refresh token with a proof for the refresh URL")
    fun refresh() {
        server.enqueue(json(200, """{"accessToken":"a.b.c","tokenType":"DPoP","expiresIn":900,"refreshToken":"${"d".repeat(64)}"}"""))
        val result = client().refresh(sessionId, refreshToken)
        val tokens = (result as IdentityResult.Success).value
        assertEquals("d".repeat(64), tokens.refreshToken)
        assertNull(tokens.sessionId)
        val sent = server.takeWithin()
        assertEquals("/v1/token/refresh", sent.path)
        assertEquals(listOf("POST" to origin() + "/v1/token/refresh"), proofs)
        assertEquals("""{"sessionId":"$sessionId","refreshToken":"$refreshToken"}""", sent.body.readUtf8())
    }

    @Test
    @DisplayName("every server problem code maps to its error; Retry-After is read")
    fun problemCodes() {
        val cases = listOf(
            problem(400, "ERR_INVALID_MSISDN") to IdentityError.InvalidPhoneNumber,
            problem(429, "ERR_RATE_LIMITED").setHeader("Retry-After", "42") to IdentityError.RateLimited(42),
            problem(503, "ERR_OTP_DELIVERY_UNAVAILABLE") to IdentityError.OtpDeliveryUnavailable,
            problem(503, "ERR_OTP_DELIVERY_FAILED") to IdentityError.OtpDeliveryFailed,
            problem(401, "ERR_INVALID_OTP") to IdentityError.InvalidOtp,
            problem(401, "ERR_OTP_EXPIRED") to IdentityError.OtpExpired,
            problem(401, "ERR_INVALID_TOKEN") to IdentityError.SessionEnded,
            problem(400, "ERR_INVALID_DPOP_PROOF") to IdentityError.InvalidDeviceProof,
            problem(400, "ERR_INVALID_INTEGRITY_TOKEN") to IdentityError.InvalidIntegrityToken,
            problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
            problem(400, "ERR_INVALID_INPUT") to IdentityError.InvalidInput,
            problem(401, "ERR_SIGN_IN_REFUSED") to IdentityError.SignInRefused,
            problem(503, "ERR_SIGN_IN_UNAVAILABLE") to IdentityError.SignInUnavailable,
            problem(500, "ERR_INTERNAL") to IdentityError.UnexpectedResponse(500),
            problem(418, "ERR_SOMETHING_NEW") to IdentityError.UnexpectedResponse(418),
        )
        for ((response, want) in cases) {
            server.enqueue(response)
            assertEquals(IdentityResult.Failure(want), client().enrol(requestId, "123456"))
        }
    }

    @Test
    @DisplayName("responses outside the contract are UnexpectedResponse, never a success")
    fun outsideTheContract() {
        val cases = listOf(
            json(200, "{not json"),
            json(200, """{"accessToken":"a"}"""), // missing fields
            json(200, enrolled.replace("\"DPoP\"", "\"Bearer\"")), // wrong token type
            json(200, enrolled.replace(sessionId, "sess_short")), // malformed session id
            json(200, enrolled.replace("\"expiresIn\":900", "\"expiresIn\":0")),
            json(201, enrolled), // an unexpected success status
            MockResponse().setResponseCode(200).setHeader("Content-Type", "text/html").setBody(enrolled),
            MockResponse().setResponseCode(502).setHeader("Content-Type", "text/html").setBody("<html>gateway</html>"),
            problem(400, "x").setBody("{broken"),
            json(200, "{\"pad\":\"" + "x".repeat(IdentityClient.MAX_RESPONSE_BYTES.toInt()) + "\"}"), // oversized
        )
        cases.forEachIndexed { i, response ->
            server.enqueue(response)
            val result = client().enrol(requestId, "123456")
            assertTrue(result is IdentityResult.Failure && result.error is IdentityError.UnexpectedResponse, "case $i: $result")
        }
    }

    @Test
    @DisplayName("a timeout is a Network failure")
    fun timeout() {
        server.enqueue(json(200, enrolled).setBodyDelay(2, TimeUnit.SECONDS))
        val impatient = IdentityClient.defaultHttpClient().newBuilder().readTimeout(200, TimeUnit.MILLISECONDS).build()
        assertEquals(IdentityResult.Failure(IdentityError.Network), client(http = impatient).enrol(requestId, "123456"))
    }

    @Test
    @DisplayName("a refused connection is a Network failure")
    fun connectionRefused() {
        val gone = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
        val url = gone.url("/").toString()
        gone.shutdown()
        val result = IdentityClient(url, proofSource).requestOtp("+919876543210")
        assertEquals(IdentityResult.Failure(IdentityError.Network), result)
    }

    @Test
    @DisplayName("redirects are never followed: the proof goes nowhere else")
    fun noRedirects() {
        val elsewhere = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
        try {
            server.enqueue(MockResponse().setResponseCode(307).setHeader("Location", elsewhere.url("/v1/otp/validate").toString()))
            val result = client().enrol(requestId, "123456")
            assertTrue(result is IdentityResult.Failure, "$result")
            assertEquals(0, elsewhere.requestCount, "the redirect was followed")
        } finally {
            elsewhere.shutdown()
        }
    }

    @Test
    @DisplayName("input the server would refuse is refused locally, and nothing is sent or signed")
    fun refusesInvalidInput() {
        val c = client()
        val refused = listOf(
            c.requestOtp("9876543210"),
            c.requestOtp("+0123456789"),
            c.enrol("req_short", "123456"),
            c.enrol(requestId, "12345"),
            c.refresh("sess_short", refreshToken),
            c.refresh(sessionId, "not-hex"),
        )
        refused.forEach { assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), it) }
        assertEquals(0, server.requestCount)
        assertTrue(proofs.isEmpty(), "a proof was signed for a refused request")
    }

    @Test
    @DisplayName("deleteAccount sends the session and refresh token with a proof for the deletion URL, no integrity token, and succeeds only on 204")
    fun deleteAccount() {
        server.enqueue(MockResponse().setResponseCode(204))
        var integrityAsked = false
        val result = client(integrity = { integrityAsked = true; "integrity-token" }).deleteAccount(sessionId, refreshToken)
        assertEquals(IdentityResult.Success(Unit), result)

        val sent = server.takeWithin()
        assertEquals("POST", sent.method)
        assertEquals("/v1/account/delete", sent.path)
        assertEquals(listOf("POST" to origin() + "/v1/account/delete"), proofs)
        assertEquals("proof-1", sent.getHeader("DPoP"))
        assertNull(sent.getHeader("Integrity-Token"))
        assertFalse(integrityAsked, "deletion must not spend integrity quota")
        assertEquals("""{"sessionId":"$sessionId","refreshToken":"$refreshToken"}""", sent.body.readUtf8())
    }

    @Test
    @DisplayName("deleteAccount: anything but 204 is not a deletion; refusals map to their errors")
    fun deleteAccountRefusals() {
        val cases = listOf(
            json(200, "{}") to IdentityError.UnexpectedResponse(200),
            problem(401, "ERR_INVALID_TOKEN") to IdentityError.SessionEnded,
            problem(400, "ERR_INVALID_DPOP_PROOF") to IdentityError.InvalidDeviceProof,
            problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
            MockResponse().setResponseCode(302).setHeader("Location", "https://elsewhere.example.test/") to IdentityError.UnexpectedResponse(302),
        )
        for ((response, error) in cases) {
            server.enqueue(response)
            assertEquals(IdentityResult.Failure(error), client().deleteAccount(sessionId, refreshToken))
        }
        assertEquals(cases.size, server.requestCount, "a redirect must not be followed")
    }

    @Test
    @DisplayName("deleteAccount refuses malformed input without sending, and reports no answer as Network")
    fun deleteAccountInputAndNetwork() {
        assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), client().deleteAccount("sess_x", refreshToken))
        assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), client().deleteAccount(sessionId, "short"))
        assertEquals(0, server.requestCount)
        assertTrue(proofs.isEmpty())

        val gone = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
        val url = gone.url("/").toString()
        gone.shutdown()
        assertEquals(IdentityResult.Failure(IdentityError.Network), IdentityClient(url, proofSource).deleteAccount(sessionId, refreshToken))
    }

    @Test
    @DisplayName("a device key that cannot sign (Keystore failure) sends nothing and is DeviceProofUnavailable, never an exception")
    fun deviceProofFailure() {
        val failures = listOf(
            java.security.ProviderException("keystore unavailable"),
            java.security.KeyStoreException("locked"),
            IllegalStateException("key invalidated"),
        )
        for (failure in failures) {
            val client = IdentityClient(origin(), DeviceProofs { _, _ -> throw failure })
            val unavailable = IdentityResult.Failure(IdentityError.DeviceProofUnavailable)
            assertEquals(unavailable, client.enrol(requestId, "123456"), "$failure")
            assertEquals(unavailable, client.refresh(sessionId, refreshToken), "$failure")
            assertEquals(unavailable, client.deleteAccount(sessionId, refreshToken), "$failure")
        }
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("a request is never resent with the same single-use proof when a reused connection drops after sending it")
    fun noTransparentResend() {
        // The first call leaves a pooled connection; the server reads the
        // second request on it and closes without answering. OkHttp's default
        // would resend that request, with the same proof, on a new connection.
        server.enqueue(MockResponse().setResponseCode(204))
        server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST))
        server.enqueue(MockResponse().setResponseCode(204))
        val client = client()
        assertEquals(IdentityResult.Success(Unit), client.deleteAccount(sessionId, refreshToken))
        assertEquals(IdentityResult.Failure(IdentityError.Network), client.deleteAccount(sessionId, refreshToken))
        assertEquals(2, server.requestCount, "the request was resent")
        assertEquals(listOf("proof-1", "proof-2"), (1..2).map { server.takeWithin().getHeader("DPoP") })
        assertFalse(IdentityClient.defaultHttpClient().retryOnConnectionFailure)
    }

    @Test
    @DisplayName("a 204 is not success for the other endpoints")
    fun noContentElsewhere() {
        server.enqueue(MockResponse().setResponseCode(204))
        assertEquals(IdentityResult.Failure(IdentityError.UnexpectedResponse(204)), client().refresh(sessionId, refreshToken))
    }

    @Test
    @DisplayName("the base URL must be an https origin (plain http only for loopback)")
    fun baseUrlRules() {
        assertThrows<IllegalArgumentException> { IdentityClient("http://identity.example.test", proofSource) }
        assertThrows<IllegalArgumentException> { IdentityClient("https://identity.example.test/api", proofSource) }
        assertThrows<IllegalArgumentException> { IdentityClient("not a url", proofSource) }
        IdentityClient("https://identity.example.test/", proofSource) // a trailing slash is fine
    }

    @Test
    @DisplayName("issued tokens never appear in toString, and errors carry no response text")
    fun nothingSensitiveLeaks() {
        server.enqueue(json(200, enrolled))
        val tokens = (client().enrol(requestId, "123456") as IdentityResult.Success).value
        val shown = tokens.toString()
        assertFalse(shown.contains("eyJ.access.token") || shown.contains(refreshToken) || shown.contains(sessionId), shown)

        server.enqueue(problem(401, "ERR_INVALID_OTP").setBody("""{"code":"ERR_INVALID_OTP","detail":"SECRET-ECHO 123456"}"""))
        val failure = client().enrol(requestId, "123456").toString()
        assertFalse(failure.contains("SECRET-ECHO") || failure.contains("123456"), failure)
    }

    // -------------------------------------------------------------------------
    // Google sign-in, logout and revoke-all (ADR-0035 D35.4, D35.9)
    // -------------------------------------------------------------------------

    /** A JWS-shaped stand-in for a Google ID token: three base64url parts. */
    private val idToken = listOf("eyJhbGciOiJSUzI1NiJ9", "eyJzdWIiOiJ0ZXN0In0", "c2lnbmF0dXJl").joinToString(".")
    private val nonceSeed = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"

    @Test
    @DisplayName("signInWithGoogle sends the documented body with a proof for its URL and an integrity token bound to it, and maps the 200")
    fun googleSignIn() {
        server.enqueue(json(200, enrolled))
        var boundTo: String? = null
        val result = client(integrity = { proof -> boundTo = proof; "integrity-token" }).signInWithGoogle(idToken, nonceSeed)
        val tokens = (result as IdentityResult.Success).value
        assertEquals("eyJ.access.token", tokens.accessToken)
        assertEquals(refreshToken, tokens.refreshToken)
        assertEquals(900L, tokens.expiresInSeconds)
        assertEquals(sessionId, tokens.sessionId)

        val sent = server.takeWithin()
        assertEquals("POST", sent.method)
        assertEquals("/v1/auth/google", sent.path)
        assertTrue(sent.getHeader("Content-Type")!!.startsWith("application/json"))
        assertEquals(listOf("POST" to origin() + "/v1/auth/google"), proofs)
        assertEquals("proof-1", sent.getHeader("DPoP"))
        assertEquals("proof-1", boundTo, "the integrity token must be bound to the proof sent")
        assertEquals("integrity-token", sent.getHeader("Integrity-Token"))
        assertEquals("""{"idToken":"$idToken","nonceSeed":"$nonceSeed"}""", sent.body.readUtf8())
    }

    @Test
    @DisplayName("signInWithGoogle asks for an integrity token every time, like enrolment, and sends none when there is none")
    fun googleSignInIntegrity() {
        var now = 1_760_000_000L
        var asked = 0
        val client = IdentityClient(origin(), proofSource, { asked++; "integrity-token" }, nowSeconds = { now })
        assertEquals("integrity-token", refreshSends(client))
        now += 60
        server.enqueue(json(200, enrolled))
        client.signInWithGoogle(idToken, nonceSeed)
        assertEquals("integrity-token", server.takeWithin().getHeader("Integrity-Token"), "a sign-in issues a session: always due")
        assertEquals(2, asked)
        now += 60
        assertNull(refreshSends(client), "a minute after a sign-in, a refresh is not due")

        server.enqueue(json(200, enrolled))
        client().signInWithGoogle(idToken, nonceSeed)
        assertNull(server.takeWithin().getHeader("Integrity-Token"))
    }

    @Test
    @DisplayName("signInWithGoogle maps the Google refusal and unavailability, and keeps the shared codes")
    fun googleSignInProblems() {
        val cases = listOf(
            problem(401, "ERR_SIGN_IN_REFUSED") to IdentityError.SignInRefused,
            problem(503, "ERR_SIGN_IN_UNAVAILABLE") to IdentityError.SignInUnavailable,
            problem(400, "ERR_INVALID_DPOP_PROOF") to IdentityError.InvalidDeviceProof,
            problem(400, "ERR_INVALID_INTEGRITY_TOKEN") to IdentityError.InvalidIntegrityToken,
            problem(400, "ERR_INVALID_INPUT") to IdentityError.InvalidInput,
            problem(413, "ERR_BODY_TOO_LARGE") to IdentityError.InvalidInput,
            problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
            problem(500, "ERR_INTERNAL") to IdentityError.UnexpectedResponse(500),
        )
        for ((response, want) in cases) {
            server.enqueue(response)
            assertEquals(IdentityResult.Failure(want), client().signInWithGoogle(idToken, nonceSeed))
        }
        // The Google codes are not reused for anything else: on refresh they
        // map the same way, and ERR_INVALID_TOKEN is still SessionEnded.
        server.enqueue(problem(401, "ERR_INVALID_TOKEN"))
        assertEquals(IdentityResult.Failure(IdentityError.SessionEnded), client().refresh(sessionId, refreshToken))
    }

    @Test
    @DisplayName("signInWithGoogle: responses outside the contract are UnexpectedResponse, never a session")
    fun googleSignInOutsideTheContract() {
        val cases = listOf(
            MockResponse().setResponseCode(204),
            json(200, "{not json"),
            json(200, """{"accessToken":"a"}"""),
            json(200, enrolled.replace("\"DPoP\"", "\"Bearer\"")),
            json(200, enrolled.replace(sessionId, "sess_short")),
            json(200, enrolled.replace(refreshToken, "not-hex")),
            json(201, enrolled),
            MockResponse().setResponseCode(200).setHeader("Content-Type", "text/html").setBody(enrolled),
            MockResponse().setResponseCode(503).setHeader("Content-Type", "text/html").setBody("<html>busy</html>"),
            MockResponse().setResponseCode(307).setHeader("Location", "https://elsewhere.example.test/"),
        )
        cases.forEachIndexed { i, response ->
            server.enqueue(response)
            val result = client().signInWithGoogle(idToken, nonceSeed)
            assertTrue(result is IdentityResult.Failure && result.error is IdentityError.UnexpectedResponse, "case $i: $result")
        }
        assertEquals(cases.size, server.requestCount, "a redirect must not be followed")
    }

    @Test
    @DisplayName("signInWithGoogle refuses a malformed ID token or seed locally, signing and sending nothing")
    fun googleSignInInput() {
        val c = client()
        val refused = listOf(
            c.signInWithGoogle("", nonceSeed),
            c.signInWithGoogle("only.two", nonceSeed),
            c.signInWithGoogle("a.b.c.d", nonceSeed),
            c.signInWithGoogle("a.b.c=", nonceSeed),
            c.signInWithGoogle("a.b+.c", nonceSeed),
            c.signInWithGoogle("a.b.c\n", nonceSeed),
            c.signInWithGoogle("a.b." + "c".repeat(IdentityInput.MAX_ID_TOKEN_BYTES), nonceSeed), // over 6 KiB
            c.signInWithGoogle(idToken, ""),
            c.signInWithGoogle(idToken, nonceSeed.dropLast(1)),
            c.signInWithGoogle(idToken, nonceSeed + "A"),
            c.signInWithGoogle(idToken, nonceSeed.dropLast(1) + "="),
        )
        refused.forEach { assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), it) }
        assertEquals(0, server.requestCount)
        assertTrue(proofs.isEmpty(), "a proof was signed for a refused request")

        // The largest token the server accepts is sent.
        val largest = "a.b." + "c".repeat(IdentityInput.MAX_ID_TOKEN_BYTES - 4)
        assertEquals(IdentityInput.MAX_ID_TOKEN_BYTES, largest.length)
        server.enqueue(json(200, enrolled))
        assertTrue(c.signInWithGoogle(largest, nonceSeed) is IdentityResult.Success)
    }

    /** logout and revokeAll, by route. */
    private val signOuts: List<Pair<String, (IdentityClient, String, String) -> IdentityResult<Unit>>> = listOf(
        "/v1/session/logout" to { c, s, t -> c.logout(s, t) },
        "/v1/session/revoke-all" to { c, s, t -> c.revokeAll(s, t) },
    )

    @Test
    @DisplayName("logout and revokeAll send the session and refresh token with a proof for their own URL, no integrity token, and succeed on 204")
    fun signOutShapes() {
        for ((route, call) in signOuts) {
            proofs.clear()
            server.enqueue(MockResponse().setResponseCode(204))
            var integrityAsked = false
            val result = call(client(integrity = { integrityAsked = true; "integrity-token" }), sessionId, refreshToken)
            assertEquals(IdentityResult.Success(Unit), result, route)

            val sent = server.takeWithin()
            assertEquals("POST", sent.method)
            assertEquals(route, sent.path)
            assertEquals(listOf("POST" to origin() + route), proofs, "the proof must name $route")
            assertEquals("proof-1", sent.getHeader("DPoP"))
            assertNull(sent.getHeader("Integrity-Token"))
            assertFalse(integrityAsked, "$route must not spend integrity quota")
            assertEquals("""{"sessionId":"$sessionId","refreshToken":"$refreshToken"}""", sent.body.readUtf8())
        }
    }

    @Test
    @DisplayName("logout and revokeAll: anything but 204 is not a sign-out; refusals map to their errors; a retry gets a fresh proof")
    fun signOutRefusals() {
        for ((route, call) in signOuts) {
            val cases = listOf(
                json(200, "{}") to IdentityError.UnexpectedResponse(200),
                problem(401, "ERR_INVALID_TOKEN") to IdentityError.SessionEnded,
                problem(400, "ERR_INVALID_DPOP_PROOF") to IdentityError.InvalidDeviceProof,
                problem(400, "ERR_INVALID_INPUT") to IdentityError.InvalidInput,
                problem(413, "ERR_BODY_TOO_LARGE") to IdentityError.InvalidInput,
                problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to IdentityError.TemporarilyUnavailable,
                MockResponse().setResponseCode(503).setHeader("Content-Type", "text/html").setBody("<html>busy</html>") to IdentityError.UnexpectedResponse(503),
                MockResponse().setResponseCode(302).setHeader("Location", "https://elsewhere.example.test/") to IdentityError.UnexpectedResponse(302),
            )
            val before = server.requestCount
            proofs.clear()
            for ((response, error) in cases) {
                server.enqueue(response)
                assertEquals(IdentityResult.Failure(error), call(client(), sessionId, refreshToken), "$route: $error")
            }
            assertEquals(cases.size, server.requestCount - before, "$route: a redirect must not be followed")
            assertEquals(cases.size, proofs.size, "$route: every attempt signs its own proof")
            repeat(cases.size) { server.takeWithin() }
        }
    }

    @Test
    @DisplayName("logout and revokeAll refuse malformed input without signing or sending, and report no answer as Network")
    fun signOutInputAndNetwork() {
        for ((route, call) in signOuts) {
            assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), call(client(), "sess_x", refreshToken), route)
            assertEquals(IdentityResult.Failure(IdentityError.InvalidInput), call(client(), sessionId, "short"), route)
        }
        assertEquals(0, server.requestCount)
        assertTrue(proofs.isEmpty())

        val gone = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
        val url = gone.url("/").toString()
        gone.shutdown()
        val offline = IdentityClient(url, proofSource)
        for ((route, call) in signOuts) {
            assertEquals(IdentityResult.Failure(IdentityError.Network), call(offline, sessionId, refreshToken), route)
        }
        assertEquals(IdentityResult.Failure(IdentityError.Network), offline.signInWithGoogle(idToken, nonceSeed))
    }

    @Test
    @DisplayName("a device key that cannot sign sends nothing on Google sign-in, logout or revoke-all")
    fun newRoutesDeviceProofFailure() {
        val client = IdentityClient(origin(), DeviceProofs { _, _ -> throw java.security.ProviderException("keystore unavailable") })
        val unavailable = IdentityResult.Failure(IdentityError.DeviceProofUnavailable)
        assertEquals(unavailable, client.signInWithGoogle(idToken, nonceSeed))
        assertEquals(unavailable, client.logout(sessionId, refreshToken))
        assertEquals(unavailable, client.revokeAll(sessionId, refreshToken))
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("the ID token and seed never appear in a result, and a Google sign-in result hides its tokens")
    fun googleSignInLeaksNothing() {
        server.enqueue(json(200, enrolled))
        val shown = (client().signInWithGoogle(idToken, nonceSeed) as IdentityResult.Success).value.toString()
        for (secret in listOf("eyJ.access.token", refreshToken, sessionId, idToken, nonceSeed)) {
            assertFalse(shown.contains(secret), shown)
        }
        server.enqueue(problem(401, "ERR_SIGN_IN_REFUSED").setBody("""{"code":"ERR_SIGN_IN_REFUSED","detail":"SECRET-ECHO $idToken"}"""))
        val failure = client().signInWithGoogle(idToken, nonceSeed).toString()
        assertFalse(failure.contains("SECRET-ECHO") || failure.contains(idToken) || failure.contains(nonceSeed), failure)
        assertEquals("Failure(error=SignInRefused)", failure)
    }

    /** Runs [block] and returns how long it took, in milliseconds of real time. */
    private fun <T> timed(block: () -> T): Pair<T, Long> {
        val start = System.nanoTime()
        val result = block()
        return result to (System.nanoTime() - start) / 1_000_000
    }

    @Test
    @DisplayName("logout and revokeAll: a per-request timeout bounds the whole call, and running out of it is Network")
    fun signOutTimeoutPropagates() {
        for ((route, call) in signOutTimeouts) {
            server.enqueue(MockResponse().setResponseCode(204).setHeadersDelay(3, TimeUnit.SECONDS))
            val (result, took) = timed { call(client(), sessionId, refreshToken, 300L) }
            assertEquals(IdentityResult.Failure(IdentityError.Network), result, route)
            assertTrue(took < 2_500, "$route: the call ran ${took} ms past a 300 ms timeout")
            assertEquals(route, server.takeWithin().path)
        }
    }

    @Test
    @DisplayName("a per-request timeout that is long enough lets the call succeed")
    fun signOutTimeoutLongEnough() {
        for ((route, call) in signOutTimeouts) {
            server.enqueue(MockResponse().setResponseCode(204).setHeadersDelay(200, TimeUnit.MILLISECONDS))
            assertEquals(IdentityResult.Success(Unit), call(client(), sessionId, refreshToken, 5_000L), route)
            server.takeWithin()
        }
    }

    @Test
    @DisplayName("a per-request timeout never extends the client's own call timeout")
    fun signOutTimeoutNeverLonger() {
        val short = IdentityClient.defaultHttpClient().newBuilder().callTimeout(300, TimeUnit.MILLISECONDS).build()
        for ((route, call) in signOutTimeouts) {
            server.enqueue(MockResponse().setResponseCode(204).setHeadersDelay(3, TimeUnit.SECONDS))
            val (result, took) = timed { call(client(http = short), sessionId, refreshToken, 60_000L) }
            assertEquals(IdentityResult.Failure(IdentityError.Network), result, route)
            assertTrue(took < 2_500, "$route: a 60 s request timeout outlived the client's 300 ms call timeout (${took} ms)")
            server.takeWithin()
        }
    }

    @Test
    @DisplayName("a per-request timeout also ends a call stuck looking up the host, and that call sends nothing later")
    fun signOutTimeoutCoversDns() {
        // A lookup that blocks and ignores cancellation, as the system resolver can.
        val slowDns = object : Dns {
            override fun lookup(hostname: String): List<InetAddress> {
                Thread.sleep(2_000)
                return listOf(InetAddress.getByName("127.0.0.1"))
            }
        }
        val http = IdentityClient.defaultHttpClient().newBuilder().dns(slowDns).build()
        val named = IdentityClient("http://localhost:${server.port}", proofSource, IntegrityTokens { null }, http)
        for ((route, call) in signOutTimeouts) {
            server.enqueue(MockResponse().setResponseCode(204))
            val (result, took) = timed { call(named, sessionId, refreshToken, 300L) }
            assertEquals(IdentityResult.Failure(IdentityError.Network), result, route)
            assertTrue(took < 1_500, "$route: the caller waited ${took} ms for a 300 ms timeout")
        }
        Thread.sleep(2_500) // both lookups have ended by now
        assertEquals(0, server.requestCount, "a timed-out call was sent once its lookup ended")
    }

    @Test
    @DisplayName("a 503 with Retry-After: 0 is answered, never resent: the same proof and token go out once")
    fun aRetryAfterZeroIsNotResent() {
        // Independent AI review of #329, finding 2: OkHttp's follow-up logic
        // resends the identical request on a 503 with Retry-After: 0, whatever
        // retryOnConnectionFailure says, unless the body is one-shot.
        server.enqueue(
            MockResponse().setResponseCode(503).setHeader("Retry-After", "0")
                .setHeader("Content-Type", "application/problem+json").setBody("""{"code":"ERR_TEMPORARILY_UNAVAILABLE"}"""),
        )
        server.enqueue(MockResponse().setResponseCode(204)) // what a resend would be given
        val result = client().logout(sessionId, refreshToken)
        assertTrue(result is IdentityResult.Failure, "a resent request reached the 204: $result")
        Thread.sleep(300) // a resend would arrive at once
        assertEquals(1, server.requestCount, "the identical request was sent more than once")
    }

    /** logout and revokeAll with a per-request timeout, by route. */
    private val signOutTimeouts: List<Pair<String, (IdentityClient, String, String, Long) -> IdentityResult<Unit>>> = listOf(
        "/v1/session/logout" to { c, s, t, ms -> c.logout(s, t, ms) },
        "/v1/session/revoke-all" to { c, s, t, ms -> c.revokeAll(s, t, ms) },
    )

    @Test
    @DisplayName("the existing endpoints keep their routes")
    fun routesUnchanged() {
        assertEquals("/v1/otp/request", IdentityRoutes.OTP_REQUEST)
        assertEquals("/v1/otp/validate", IdentityRoutes.ENROLMENT)
        assertEquals("/v1/token/refresh", IdentityRoutes.REFRESH)
        assertEquals("/v1/account/delete", IdentityRoutes.ACCOUNT_DELETION)
        assertEquals("/v1/auth/google", IdentityRoutes.GOOGLE_SIGN_IN)
        assertEquals("/v1/session/logout", IdentityRoutes.LOGOUT)
        assertEquals("/v1/session/revoke-all", IdentityRoutes.REVOKE_ALL)
    }
}
