package com.callscreen.core.auth

import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.security.dpop.DpopProofFactory
import com.callscreen.core.security.dpop.GoogleNonce
import java.net.InetAddress
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertFalse
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * Google sign-in through the authenticator: the real IdentityClient against a
 * local fake of identity, a real software device key, and a fake Google
 * (GoogleCredentialSource). Nothing here reaches Google or a real server.
 */
@DisplayName("Google sign-in orchestration")
class GoogleSignInAuthenticatorTest {

    private lateinit var server: MockWebServer
    private val blobs = TestBlobs()
    private val store = EncryptedSessionStore(TestSessionKey(), blobs)
    private val now = 1_760_000_000L

    /** One device key: it signs the proofs AND makes the nonces, as in the app. */
    private val device = DpopProofFactory(TestProofKey())
    private var nonceFails = false
    private val nonces = GoogleSignInNonces {
        if (nonceFails) throw java.security.ProviderException("keystore unavailable")
        val seed = GoogleNonce.newSeed()
        GoogleNonceRequest(GoogleNonce.of(device, seed), seed)
    }

    private val sessionId = "sess_" + "b".repeat(64)
    private val rt1 = "1".repeat(64)

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun authenticator(googleNonces: GoogleSignInNonces? = nonces): IdentityAuthenticator {
        val http = IdentityClient.defaultHttpClient().newBuilder().readTimeout(500, TimeUnit.MILLISECONDS).build()
        // The real factory signs only https URLs; the local fake is plain http on
        // loopback and does not check htu, so the scheme is rewritten for it.
        val proofs = DeviceProofs { method, htu -> device.proof(method, htu.replaceFirst("http://", "https://")) }
        val client = IdentityClient(server.url("/").toString(), proofs, httpClient = http)
        return IdentityAuthenticator(client, store, nowSeconds = { now }, io = Dispatchers.IO, googleNonces = googleNonces)
    }

    /** A fake Google that records every nonce it was asked for. */
    private class FakeGoogle(private val answer: suspend (Int) -> GoogleCredentialResult) : GoogleCredentialSource {
        val asked = mutableListOf<String>()
        override suspend fun idToken(nonce: String): GoogleCredentialResult {
            asked += nonce
            return answer(asked.size)
        }
    }

    /** A JWS-shaped stand-in for Google's n-th ID token. */
    private fun idToken(n: Int) = "eyJhbGciOiJSUzI1NiJ9.dG9rZW4t$n.c2ln"

    private fun tokens() = FakeGoogle { GoogleCredentialResult.Token(idToken(it)) }

    private fun issued() = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json")
        .setBody("""{"accessToken":"access-1","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt1","sessionId":"$sessionId"}""")

    private fun problem(status: Int, code: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/problem+json").setBody("""{"code":"$code"}""")

    private fun body(json: String) = Json.parseToJsonElement(json).jsonObject

    @Test
    @DisplayName("signs in: the nonce Google was asked for is the server's recomputation from the proof's own key and the sent seed")
    fun signsInWithOneKeyForNonceAndProof() = runBlocking {
        server.enqueue(issued())
        val google = tokens()
        val auth = authenticator()
        assertEquals(GoogleSignInOutcome.SignedIn, auth.signInWithGoogle(google))
        assertEquals(SessionState.SignedIn, auth.sessionState.value)
        assertTrue(store.read() is StoredSessionResult.Present)

        val sent = server.takeRequest()
        assertEquals("/v1/auth/google", sent.path)
        val fields = body(sent.body.readUtf8())
        val seed = requireNotNull(fields["nonceSeed"]).jsonPrimitive.content
        assertEquals(idToken(1), requireNotNull(fields["idToken"]).jsonPrimitive.content)
        val proofKey = proofKeyThumbprint(requireNotNull(sent.getHeader("DPoP")))
        assertEquals(device.jwk.thumbprint, proofKey, "the proof must be signed by the device key")
        assertEquals(GoogleNonce.of(proofKey, seed), google.asked.single(), "the nonce must be bound to the proof's key and the sent seed")
    }

    @Test
    @DisplayName("without a nonce source Google sign-in is NotConfigured: Google is not asked and nothing is sent")
    fun notConfigured() = runBlocking {
        val google = tokens()
        assertEquals(GoogleSignInOutcome.NotConfigured, authenticator(googleNonces = null).signInWithGoogle(google))
        assertTrue(google.asked.isEmpty())
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("a stored session is never replaced: AlreadySignedIn, and Google is not asked")
    fun alreadySignedIn() = runBlocking {
        server.enqueue(issued())
        val auth = authenticator()
        assertEquals(EnrolOutcome.Enrolled, auth.enrol("req_" + "a".repeat(64), "123456"))
        val google = tokens()
        assertEquals(GoogleSignInOutcome.AlreadySignedIn, auth.signInWithGoogle(google))
        assertTrue(google.asked.isEmpty())
        assertEquals(1, server.requestCount, "only the enrolment was sent")
    }

    @Test
    @DisplayName("a closed sheet, no Google account, or no Google sign-in on the phone sends nothing and stores nothing")
    fun credentialOutcomes() = runBlocking {
        val cases = mapOf(
            GoogleCredentialResult.Cancelled to GoogleSignInOutcome.Cancelled,
            GoogleCredentialResult.NoCredential to GoogleSignInOutcome.NoGoogleAccount,
            GoogleCredentialResult.Unavailable to GoogleSignInOutcome.CredentialUnavailable,
        )
        for ((answer, outcome) in cases) {
            assertEquals(outcome, authenticator().signInWithGoogle(FakeGoogle { answer }), "$answer")
        }
        assertEquals(0, server.requestCount)
        assertEquals(StoredSessionResult.Absent, store.read())
    }

    @Test
    @DisplayName("every refusal stores nothing, and every new attempt asks Google again with a new nonce: no ID token is ever sent twice")
    fun refusalsAndNoTokenReuse() = runBlocking {
        val cases = listOf(
            problem(401, "ERR_SIGN_IN_REFUSED") to GoogleSignInOutcome.Refused,
            problem(503, "ERR_SIGN_IN_UNAVAILABLE") to GoogleSignInOutcome.Unavailable,
            problem(503, "ERR_TEMPORARILY_UNAVAILABLE") to GoogleSignInOutcome.Failed(IdentityError.TemporarilyUnavailable),
            problem(400, "ERR_INVALID_DPOP_PROOF") to GoogleSignInOutcome.Failed(IdentityError.InvalidDeviceProof),
            problem(400, "ERR_INVALID_INTEGRITY_TOKEN") to GoogleSignInOutcome.Failed(IdentityError.InvalidIntegrityToken),
            MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST) to GoogleSignInOutcome.Failed(IdentityError.Network),
        )
        val google = tokens()
        val auth = authenticator()
        for ((response, outcome) in cases) {
            server.enqueue(response)
            assertEquals(outcome, auth.signInWithGoogle(google))
            assertEquals(StoredSessionResult.Absent, store.read(), "$outcome stored a session")
        }
        assertEquals(cases.size, server.requestCount, "a sign-in was resent")
        val sent = (1..cases.size).map { body(server.takeRequest().body.readUtf8()) }
        val tokensSent = sent.map { requireNotNull(it["idToken"]).jsonPrimitive.content }
        val seedsSent = sent.map { requireNotNull(it["nonceSeed"]).jsonPrimitive.content }
        assertEquals(tokensSent.size, tokensSent.toSet().size, "an ID token was sent twice")
        assertEquals(seedsSent.size, seedsSent.toSet().size, "a seed was used twice")
        assertEquals(cases.size, google.asked.toSet().size, "Google was asked twice for one nonce")
    }

    @Test
    @DisplayName("a session that cannot be stored is StorageFailed")
    fun storageFailure() = runBlocking {
        server.enqueue(issued())
        blobs.failWrites = true
        val auth = authenticator()
        assertEquals(GoogleSignInOutcome.StorageFailed, auth.signInWithGoogle(tokens()))
        assertEquals(SessionState.SignedOut(SessionEndCause.STORAGE_FAILED), auth.sessionState.value)
    }

    @Test
    @DisplayName("Google is asked outside the lock; a session stored while its sheet is open wins, and the token is not sent")
    fun sheetOpenOutsideTheLock() = runBlocking {
        val auth = authenticator()
        val google = FakeGoogle {
            // The sheet is open: another sign-in completes meanwhile. With the
            // lock held here this would deadlock; the timeout turns that into a failure.
            server.enqueue(issued())
            withTimeout(5_000) { auth.enrol("req_" + "a".repeat(64), "123456") }
            GoogleCredentialResult.Token(idToken(it))
        }
        assertEquals(GoogleSignInOutcome.AlreadySignedIn, auth.signInWithGoogle(google))
        assertEquals(1, server.requestCount)
        assertEquals("/v1/otp/validate", server.takeRequest().path, "the Google token was sent")
    }

    @Test
    @DisplayName("a device key that cannot make a nonce asks nothing and sends nothing")
    fun nonceFailure() = runBlocking {
        nonceFails = true
        val google = tokens()
        assertEquals(GoogleSignInOutcome.Failed(IdentityError.DeviceProofUnavailable), authenticator().signInWithGoogle(google))
        assertTrue(google.asked.isEmpty())
        assertEquals(0, server.requestCount)
    }

    @Test
    @DisplayName("nonces, seeds and ID tokens never appear in toString")
    fun redaction() {
        val request = nonces.create()
        val token = GoogleCredentialResult.Token(idToken(1))
        for (shown in listOf(request.toString(), token.toString())) {
            assertFalse(shown.contains(request.nonce) || shown.contains(request.seed) || shown.contains(idToken(1)), shown)
        }
    }
}
