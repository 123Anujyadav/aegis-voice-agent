package com.callscreen.core.auth

import com.callscreen.core.datastore.session.BlobStore
import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.network.identity.IdentityRoutes
import com.callscreen.core.network.identity.IntegrityTokens
import com.callscreen.core.network.identity.ProofClock
import com.callscreen.core.security.dpop.DpopProofFactory
import com.callscreen.core.security.dpop.GoogleNonce
import java.net.InetAddress
import java.text.SimpleDateFormat
import java.util.Base64
import java.util.Date
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNotEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * A blob store whose writes are cancellable, as DataStore's are: a write by a
 * cancelled caller fails instead of landing.
 */
private class CancellableBlobs : BlobStore {
    @Volatile private var bytes: ByteArray? = null
    override suspend fun read(): ByteArray? = bytes
    override suspend fun write(bytes: ByteArray) {
        currentCoroutineContext().ensureActive()
        this.bytes = bytes.copyOf()
    }
    override suspend fun clear() {
        currentCoroutineContext().ensureActive()
        bytes = null
    }
}

/**
 * Answers the first request with [first]. The second (the retry) waits until
 * [gate] opens, so a test can cancel the caller while the retry is in flight.
 */
private class GatedRetry(private val first: MockResponse, private val retry: MockResponse) : Dispatcher() {
    val count = AtomicInteger()
    val retryArrived = CountDownLatch(1)
    val gate = CountDownLatch(1)
    override fun dispatch(request: RecordedRequest): MockResponse {
        if (count.incrementAndGet() == 1) return first
        retryArrived.countDown()
        gate.await(10, TimeUnit.SECONDS)
        return retry
    }
}

/**
 * Independent AI review of #329, finding 6: the clock correction (F1) on
 * enrolment and Google sign-in, end to end through the authenticator. It uses
 * a real software device key whose proofs are dated by [ProofClock], wired as
 * the app wires it (IdentityModule.DeviceKey). Identity is a local fake;
 * nothing reaches Google or a real server.
 */
@DisplayName("Sign-in after a clock correction")
class SignInClockRetryTest {

    private lateinit var server: MockWebServer
    private val blobs = CancellableBlobs()
    private val store = EncryptedSessionStore(TestSessionKey(), blobs)
    private val device = 1_760_000_000L
    private val clock = ProofClock { device }
    private val key = DpopProofFactory(TestProofKey(), nowSeconds = clock::nowSeconds)

    private val nonces = GoogleSignInNonces {
        val seed = GoogleNonce.newSeed()
        GoogleNonceRequest(GoogleNonce.of(key, seed), seed)
    }

    /** Every proof an integrity token was asked for. */
    private val integrityFor = mutableListOf<String>()

    private val requestId = "req_" + "a".repeat(64)
    private val sessionId = "sess_" + "b".repeat(64)
    private val rt1 = "1".repeat(64)

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun authenticator(): IdentityAuthenticator {
        val http = IdentityClient.defaultHttpClient().newBuilder().readTimeout(10, TimeUnit.SECONDS).build()
        // The real factory signs only https URLs; the local fake is plain http on
        // loopback and does not check htu, so the scheme is rewritten for it.
        val proofs = DeviceProofs { method, htu -> key.proof(method, htu.replaceFirst("http://", "https://")) }
        val integrity = IntegrityTokens { proof -> integrityFor += proof; "integrity-${integrityFor.size}" }
        val client = IdentityClient(server.ipv4Origin(), proofs, integrity, http, proofClock = clock)
        return IdentityAuthenticator(
            client, store, nowSeconds = { device }, io = Dispatchers.IO, googleNonces = nonces,
            deviceKeyThumbprint = { key.jwk.thumbprint },
        )
    }

    /** A fake Google that records every nonce it was asked for and answers its n-th ID token. */
    private class FakeGoogle : GoogleCredentialSource {
        val asked = mutableListOf<String>()
        override suspend fun idToken(nonce: String): GoogleCredentialResult {
            asked += nonce
            return GoogleCredentialResult.Token("eyJhbGciOiJSUzI1NiJ9.dG9rZW4t${asked.size}.c2ln")
        }
    }

    private fun httpDate(epochSeconds: Long): String =
        SimpleDateFormat("EEE, dd MMM yyyy HH:mm:ss 'GMT'", Locale.US).apply { timeZone = TimeZone.getTimeZone("GMT") }
            .format(Date(epochSeconds * 1000))

    private fun refused(serverSeconds: Long) = MockResponse().setResponseCode(400)
        .setHeader("Content-Type", "application/problem+json").setHeader("Date", httpDate(serverSeconds))
        .setBody("""{"code":"ERR_INVALID_DPOP_PROOF"}""")

    private fun issued() = MockResponse().setResponseCode(200).setHeader("Content-Type", "application/json")
        .setBody("""{"accessToken":"access-1","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt1","sessionId":"$sessionId"}""")

    private fun claims(proof: String): JsonObject =
        Json.parseToJsonElement(String(Base64.getUrlDecoder().decode(proof.split('.')[1]))).jsonObject

    private fun RecordedRequest.proof(): String = requireNotNull(getHeader("DPoP"))
    private fun RecordedRequest.iat(): Long = requireNotNull(claims(proof())["iat"]).jsonPrimitive.long
    private fun RecordedRequest.jti(): String = requireNotNull(claims(proof())["jti"]).jsonPrimitive.content
    private fun RecordedRequest.json(): JsonObject = Json.parseToJsonElement(body.readUtf8()).jsonObject

    /** The two attempts carry distinct proofs from the same key, the retry dated by the server's time. */
    private fun assertFreshRetry(first: RecordedRequest, retry: RecordedRequest, serverSeconds: Long) {
        assertEquals(listOf(device, serverSeconds), listOf(first.iat(), retry.iat()), "the retry is not dated by the corrected clock")
        assertNotEquals(first.jti(), retry.jti(), "a proof was reused")
        assertNotEquals(first.proof(), retry.proof(), "a proof was reused")
        assertEquals(proofKeyThumbprint(first.proof()), proofKeyThumbprint(retry.proof()))
        assertEquals(listOf(first.proof(), retry.proof()), integrityFor, "an integrity token was not bound to its own proof")
        assertEquals(listOf("integrity-1", "integrity-2"), listOf(first.getHeader("Integrity-Token"), retry.getHeader("Integrity-Token")))
    }

    private suspend fun storedRefreshToken(): String? = (store.read() as? StoredSessionResult.Present)?.session?.refreshToken

    @Test
    @DisplayName("enrolment: a phone 10 minutes slow is corrected, retried once with a fresh proof, and the session is stored for this key")
    fun enrolmentRecovers() = runBlocking {
        server.enqueue(refused(device + 600))
        server.enqueue(issued())

        assertEquals(EnrolOutcome.Enrolled, authenticator().enrol(requestId, "123456"))

        val first = server.takeWithin()
        val retry = server.takeWithin()
        assertEquals(2, server.requestCount)
        assertFreshRetry(first, retry, device + 600)
        assertEquals(first.json(), retry.json(), "the same code, which the refused proof did not spend")
        val stored = (store.read() as StoredSessionResult.Present).session
        assertEquals(rt1, stored.refreshToken)
        assertEquals(proofKeyThumbprint(retry.proof()), stored.deviceKeyThumbprint, "the session must be bound to the key that signed")
        assertEquals(600, clock.offsetSeconds)
    }

    @Test
    @DisplayName("Google sign-in: corrected and retried once with the same ID token; Google is asked once")
    fun googleSignInRecovers() = runBlocking {
        server.enqueue(refused(device - 900))
        server.enqueue(issued())
        val google = FakeGoogle()

        assertEquals(GoogleSignInOutcome.SignedIn, authenticator().signInWithGoogle(google))

        val first = server.takeWithin()
        val retry = server.takeWithin()
        assertEquals(listOf(IdentityRoutes.GOOGLE_SIGN_IN, IdentityRoutes.GOOGLE_SIGN_IN), listOf(first.path, retry.path))
        assertFreshRetry(first, retry, device - 900)
        // The refused proof means the token was never reserved, so resending it is
        // safe; asking Google again would be a second sheet for nothing.
        assertEquals(1, google.asked.size)
        val body = retry.json()
        assertEquals(first.json(), body)
        // The nonce Google signed is the one the server recomputes from the retry's key and seed.
        assertEquals(google.asked.single(), GoogleNonce.of(key, requireNotNull(body["nonceSeed"]).jsonPrimitive.content))
        assertEquals(rt1, storedRefreshToken())
    }

    @Test
    @DisplayName("a retry refused again is the answer: nothing stored, Google asked once")
    fun retryLimit() = runBlocking {
        val auth = authenticator()
        server.enqueue(refused(device + 600))
        server.enqueue(refused(device + 1200))
        assertEquals(EnrolOutcome.Failed(IdentityError.InvalidDeviceProof), auth.enrol(requestId, "123456"))
        assertEquals(null, storedRefreshToken())

        server.enqueue(refused(device + 1800))
        server.enqueue(refused(device + 2400))
        val google = FakeGoogle()
        assertEquals(GoogleSignInOutcome.Failed(IdentityError.InvalidDeviceProof), auth.signInWithGoogle(google))
        assertEquals(1, google.asked.size)
        assertEquals(null, storedRefreshToken())
        assertEquals(4, server.requestCount, "more than one retry per sign-in")
    }

    @Test
    @DisplayName("Google sign-in: a retry lost to the network is not resent; the next attempt asks Google for a new token")
    fun googleRetryLostToTheNetwork() = runBlocking {
        val auth = authenticator()
        val google = FakeGoogle()
        server.enqueue(refused(device + 600))
        server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST))

        assertEquals(GoogleSignInOutcome.Failed(IdentityError.Network), auth.signInWithGoogle(google))
        assertEquals(2, server.requestCount)
        assertEquals(null, storedRefreshToken())
        server.takeWithin() // the refused first attempt
        val lost = server.takeWithin().json()

        // The lost retry may have used the token up, so it is never sent again.
        server.enqueue(issued())
        assertEquals(GoogleSignInOutcome.SignedIn, auth.signInWithGoogle(google))
        val next = server.takeWithin()
        assertEquals(2, google.asked.size)
        assertNotEquals(lost["idToken"], next.json()["idToken"])
        assertNotEquals(google.asked[0], google.asked[1], "a nonce was reused")
        // The correction is kept: the next attempt is dated right and is not refused.
        assertEquals(device + 600, next.iat())
        assertEquals(3, server.requestCount)
    }

    @Test
    @DisplayName("enrolment: a retry lost to the network is a Network failure with nothing stored")
    fun enrolmentRetryLostToTheNetwork() = runBlocking {
        server.enqueue(refused(device + 600))
        server.enqueue(MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AFTER_REQUEST))
        assertEquals(EnrolOutcome.Failed(IdentityError.Network), authenticator().enrol(requestId, "123456"))
        assertEquals(2, server.requestCount)
        assertEquals(null, storedRefreshToken())
    }

    @Test
    @DisplayName("a caller cancelled while the retry is in flight still keeps the session the server created")
    fun cancellationDuringTheRetry() = runBlocking {
        // One clock for both: the second flow's server is off from the first correction too.
        for ((flow, serverSeconds) in listOf("enrolment" to device + 600, "google" to device + 1200)) {
            store.clear()
            val gated = GatedRetry(refused(serverSeconds), issued())
            server.dispatcher = gated
            val auth = authenticator()

            val caller = launch(Dispatchers.Default) {
                if (flow == "enrolment") auth.enrol(requestId, "123456") else auth.signInWithGoogle(FakeGoogle())
            }
            assertTrue(gated.retryArrived.await(10, TimeUnit.SECONDS), "$flow: the retry was not sent")
            caller.cancel()
            gated.gate.countDown()
            caller.join()

            assertTrue(caller.isCancelled, flow)
            assertEquals(2, gated.count.get(), flow)
            // The server created a session (the code is spent, or the Google token
            // used): losing it here would leave the user signed out with nothing to retry.
            assertEquals(rt1, storedRefreshToken(), "$flow: the issued session was lost to the cancellation")
        }
    }
}
