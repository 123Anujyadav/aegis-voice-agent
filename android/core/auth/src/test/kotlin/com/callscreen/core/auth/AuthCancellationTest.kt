package com.callscreen.core.auth

import com.callscreen.core.datastore.session.BlobStore
import com.callscreen.core.datastore.session.EncryptedSessionStore
import com.callscreen.core.datastore.session.StoredSessionResult
import com.callscreen.core.network.identity.DeviceProofs
import com.callscreen.core.network.identity.IdentityClient
import com.callscreen.core.network.identity.IdentityRoutes
import java.net.InetAddress
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertTrue
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

/**
 * A blob store whose chosen write (counted from 1) or whose clears wait on a
 * gate, so a test can cancel the caller at exactly that point, as a closed
 * screen's scope would while DataStore is writing.
 */
private class GatedBlobs : BlobStore {
    @Volatile private var bytes: ByteArray? = null
    @Volatile var blockOnWrite = 0
    @Volatile var blockOnClear = false
    private var writes = 0
    val reached = CompletableDeferred<Unit>()
    val gate = CompletableDeferred<Unit>()

    override suspend fun read(): ByteArray? = bytes

    override suspend fun write(bytes: ByteArray) {
        writes++
        if (blockOnWrite != 0 && writes == blockOnWrite) {
            reached.complete(Unit)
            gate.await()
            // A real write is cancellable: a cancelled caller fails here even if
            // the gate opened before it suspended (await does not check then).
            currentCoroutineContext().ensureActive()
        }
        this.bytes = bytes
    }

    override suspend fun clear() {
        if (blockOnClear) {
            reached.complete(Unit)
            gate.await()
            // Cancellable, as in write().
            currentCoroutineContext().ensureActive()
        }
        bytes = null
    }

    fun armWrite(n: Int) {
        writes = 0
        blockOnWrite = n
    }
}

/**
 * Independent AI review of #329, finding 1: work that follows a server answer
 * must survive the caller's cancellation. Otherwise a refresh the server has
 * already rotated leaves the superseded token stored, and presenting it again
 * is reuse (the session revoked, a false theft alarm); and a confirmed
 * deletion could leave the record on disk.
 */
@DisplayName("Cancellation after the server answered")
class AuthCancellationTest {

    private lateinit var server: MockWebServer
    private val blobs = GatedBlobs()
    private val store = EncryptedSessionStore(TestSessionKey(), blobs)
    private var now = 1_760_000_000L

    private val requestId = "req_" + "a".repeat(64)
    private val sessionId = "sess_" + "b".repeat(64)
    private val rt1 = "1".repeat(64)
    private val rt2 = "2".repeat(64)

    @BeforeEach
    fun start() {
        server = MockWebServer().apply { start(InetAddress.getByName("127.0.0.1"), 0) }
    }

    @AfterEach
    fun stop() = server.shutdown()

    private fun authenticator(): IdentityAuthenticator {
        val http = IdentityClient.defaultHttpClient().newBuilder().readTimeout(2_000, TimeUnit.MILLISECONDS).build()
        val client = IdentityClient(server.ipv4Origin(), DeviceProofs { _, _ -> "proof" }, httpClient = http)
        return IdentityAuthenticator(
            client, store, nowSeconds = { now }, io = Dispatchers.IO,
            operationIds = { "0".repeat(31) + "1" },
        )
    }

    private fun json(status: Int, body: String) =
        MockResponse().setResponseCode(status).setHeader("Content-Type", "application/json").setBody(body)

    private suspend fun enrolled(auth: IdentityAuthenticator) {
        server.enqueue(
            json(200, """{"accessToken":"access-1","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt1","sessionId":"$sessionId"}"""),
        )
        assertEquals(EnrolOutcome.Enrolled, auth.enrol(requestId, "123456"))
        server.takeWithin()
    }

    @Test
    @DisplayName("a refresh the server rotated is stored even when the caller is cancelled while it is written")
    fun rotatedTokensSurviveCancellation() = runBlocking {
        val auth = authenticator()
        enrolled(auth)
        now += 901 // the access token has expired: the next request refreshes
        server.enqueue(json(200, """{"accessToken":"access-2","tokenType":"DPoP","expiresIn":900,"refreshToken":"$rt2"}"""))

        // Write 1 stores the operation id before sending; write 2 stores the
        // rotated tokens after the server answered. Cancel during write 2.
        blobs.armWrite(2)
        val caller = launch(Dispatchers.Default) { auth.accessToken() }
        withTimeout(10_000) { blobs.reached.await() }
        caller.cancel()
        blobs.gate.complete(Unit)
        caller.join()

        val stored = store.read()
        assertTrue(stored is StoredSessionResult.Present, "the session is gone: $stored")
        stored as StoredSessionResult.Present
        assertEquals(rt2, stored.session.refreshToken, "the superseded refresh token stayed stored")
        assertEquals(IdentityRoutes.REFRESH, server.takeWithin().path, "the refresh was not sent")
    }

    @Test
    @DisplayName("a deletion the server confirmed clears the record even when the caller is cancelled during the clear")
    fun confirmedDeletionClearsDespiteCancellation() = runBlocking {
        val auth = authenticator()
        enrolled(auth)
        server.enqueue(MockResponse().setResponseCode(204))

        blobs.blockOnClear = true
        val caller = launch(Dispatchers.Default) { auth.deleteAccount() }
        withTimeout(10_000) { blobs.reached.await() }
        caller.cancel()
        blobs.gate.complete(Unit)
        caller.join()

        assertEquals(StoredSessionResult.Absent, store.read(), "the record survived a confirmed deletion")
    }
}
