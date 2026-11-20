package com.callscreen.app.identity

import android.app.Activity
import android.app.Application
import android.os.Bundle
import androidx.credentials.Credential
import androidx.credentials.CustomCredential
import androidx.credentials.GetCredentialRequest
import androidx.credentials.PasswordCredential
import androidx.credentials.exceptions.GetCredentialCancellationException
import androidx.credentials.exceptions.GetCredentialInterruptedException
import androidx.credentials.exceptions.GetCredentialProviderConfigurationException
import androidx.credentials.exceptions.GetCredentialUnknownException
import androidx.credentials.exceptions.NoCredentialException
import com.callscreen.app.di.GoogleSignInGraph
import com.callscreen.app.di.accountDeletionService
import com.callscreen.core.auth.AccountDeletionOutcome
import com.callscreen.core.auth.GoogleCredentialResult
import com.callscreen.core.network.identity.IdentityError
import com.google.android.libraries.identity.googleid.GetSignInWithGoogleOption
import com.google.android.libraries.identity.googleid.GoogleIdTokenCredential
import java.util.Base64
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * The real Credential Manager source (A3) against a fake requester: what it
 * asks Google for, and how each answer maps; clearing Credential Manager's
 * state; and the wiring that leaves Google sign-in off without a client id.
 */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class CredentialManagerGoogleSignInTest {

    private val clientId = "123456789012-abcdefghijklmnopqrstuvwxyz012345.apps.googleusercontent.com"
    private val nonce = "bm9uY2UtZm9yLXRoaXMtZGV2aWNlLWtleQ"

    /** Credential Manager shows its sheet over an Activity, so the source is built from one. */
    private fun activity(): Activity = Robolectric.buildActivity(Activity::class.java).setup().get()

    /** A JWT-shaped fake ID token (googleid checks the shape); [marker] is its signature part. */
    private fun fakeIdToken(marker: String): String {
        fun b64(json: String) = Base64.getUrlEncoder().withoutPadding().encodeToString(json.toByteArray())
        return b64("""{"alg":"RS256","typ":"JWT"}""") + "." + b64("""{"sub":"1","nonce":"$nonce"}""") + "." + marker
    }

    private fun googleCredential(idToken: String): CustomCredential {
        val google = GoogleIdTokenCredential.Builder().setId("tester@example.test").setIdToken(idToken).build()
        return CustomCredential(GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_CREDENTIAL, google.data)
    }

    /** What the source makes of [credential] when Credential Manager answers with it. */
    private fun answered(credential: Credential): GoogleCredentialResult =
        runBlocking { CredentialManagerGoogleSource(clientId, CredentialRequester { credential }).idToken(nonce) }

    @Test
    fun asksForSignInWithGoogleWithTheServerClientIdAndTheNonce() = runBlocking {
        val asked = mutableListOf<GetCredentialRequest>()
        val token = fakeIdToken("c2lnbmF0dXJlLTE")
        val source = CredentialManagerGoogleSource(clientId, CredentialRequester { asked += it; googleCredential(token) })
        val result = source.idToken(nonce)
        assertTrue(result is GoogleCredentialResult.Token)
        assertEquals(token, (result as GoogleCredentialResult.Token).idToken)
        val option = asked.single().credentialOptions.single()
        assertTrue("the explicit button option: $option", option is GetSignInWithGoogleOption)
        option as GetSignInWithGoogleOption
        assertEquals(clientId, option.serverClientId)
        assertEquals(nonce, option.nonce)
    }

    @Test
    fun theSignInWithGoogleButtonsCredentialTypeIsAcceptedToo() {
        // GetSignInWithGoogleOption may answer with the SIWG type rather than the plain one.
        val token = fakeIdToken("c2l3Zw")
        val siwg = CustomCredential(GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_SIWG_CREDENTIAL, googleCredential(token).data)
        val result = answered(siwg)
        assertTrue("$result", result is GoogleCredentialResult.Token)
        assertEquals(token, (result as GoogleCredentialResult.Token).idToken)
    }

    @Test
    fun eachFailureMapsToItsOutcomeAndNothingElseIsKept() = runBlocking {
        val cases = mapOf<Exception, GoogleCredentialResult>(
            GetCredentialCancellationException() to GoogleCredentialResult.Cancelled,
            NoCredentialException() to GoogleCredentialResult.NoCredential,
            GetCredentialProviderConfigurationException() to GoogleCredentialResult.Unavailable,
            GetCredentialInterruptedException() to GoogleCredentialResult.Unavailable,
            GetCredentialUnknownException() to GoogleCredentialResult.Unavailable,
            // Not a Credential Manager exception at all: still no crash (review L4).
            IllegalStateException("provider edge case") to GoogleCredentialResult.Unavailable,
            SecurityException("platform edge case") to GoogleCredentialResult.Unavailable,
        )
        for ((thrown, expected) in cases) {
            val source = CredentialManagerGoogleSource(clientId, CredentialRequester { throw thrown })
            assertEquals(thrown.javaClass.simpleName, expected, source.idToken(nonce))
        }
    }

    @Test
    fun onlyAGoogleIdTokenCredentialGivesAToken() {
        assertEquals(GoogleCredentialResult.Unavailable, answered(PasswordCredential("someone", "password")))
        assertEquals(GoogleCredentialResult.Unavailable, answered(CustomCredential("com.example.OTHER", Bundle())))
        // The right type with data that is not a Google ID token credential.
        assertEquals(
            GoogleCredentialResult.Unavailable,
            answered(CustomCredential(GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_CREDENTIAL, Bundle())),
        )
        // A Google credential whose token is not JWT-shaped: refused, never thrown.
        val malformed = Bundle(googleCredential(fakeIdToken("c2ln")).data)
        val tokenKey = malformed.keySet().single { it.contains("ID_TOKEN") }
        malformed.putString(tokenKey, "not-a-jwt")
        assertEquals(
            GoogleCredentialResult.Unavailable,
            answered(CustomCredential(GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_CREDENTIAL, malformed)),
        )
    }

    @Test
    fun theTokenNeverAppearsInToString() {
        val token = answered(googleCredential(fakeIdToken("c2VjcmV0LW1hcmtlcg")))
        assertTrue(token is GoogleCredentialResult.Token)
        assertFalse(token.toString().contains("c2VjcmV0LW1hcmtlcg"))
    }

    @Test
    fun cancellingTheSignInIsNotSwallowed() = runBlocking {
        val source = CredentialManagerGoogleSource(clientId, CredentialRequester { throw CancellationException("screen left") })
        try {
            source.idToken(nonce)
            fail("the coroutine's cancellation was swallowed")
        } catch (e: CancellationException) {
            // expected
        }
    }

    @Test
    fun clearingIsBestEffortAndBounded() = runBlocking {
        var cleared = 0
        assertTrue(CredentialStateClearer({ cleared++ }).clear())
        assertEquals(1, cleared)
        assertFalse("a failure is swallowed", CredentialStateClearer({ throw IllegalStateException("no Play services") }).clear())
        val start = System.nanoTime()
        assertFalse("a hang is given up on", CredentialStateClearer({ awaitCancellation() }, timeoutMillis = 200).clear())
        assertTrue((System.nanoTime() - start) / 1_000_000 < 2_000)
    }

    @Test
    fun clearingIsNotLostWhenTheCallerIsCancelled() = runBlocking {
        var cleared = false
        val clearer = CredentialStateClearer({ delay(300); cleared = true })
        val job = launch { clearer.clear() }
        delay(50)
        job.cancel() // the screen closed after the server confirmed
        job.join()
        assertTrue("the clearing was abandoned with the caller", cleared)
    }

    @Test
    fun withoutAClientIdGoogleSignInIsOffAndNothingIsAsked() = runBlocking {
        val off = GoogleSignInGraph(null, null)
        assertFalse(off.isConfigured)
        assertNull(off.credentialSource(activity()))
        assertNull("no nonces, so the authenticator answers NotConfigured", off.nonces { fail("the device key was used"); throw AssertionError() })
        off.clearCredentialState() // nothing to clear, and no Credential Manager is created

        var cleared = 0
        val on = GoogleSignInGraph(clientId, CredentialStateClearer({ cleared++ }))
        assertTrue(on.isConfigured)
        assertTrue(on.nonces { fail("the key is read only when a nonce is made"); throw AssertionError() } != null)
        assertTrue(on.credentialSource(activity()) is CredentialManagerGoogleSource)
        on.clearCredentialState()
        assertEquals(1, cleared)
    }

    @Test
    fun accountDeletionClearsCredentialStateOnlyWhenTheSessionIsGone() = runBlocking {
        val outcomes = listOf(
            AccountDeletionOutcome.Deleted to 1,
            AccountDeletionOutcome.SessionEnded to 1,
            AccountDeletionOutcome.NotSignedIn to 0,
            AccountDeletionOutcome.Failed(IdentityError.Network) to 0,
        )
        for ((outcome, expectedClears) in outcomes) {
            var clears = 0
            val service = accountDeletionService({ true }, { outcome }, { clears++ })
            assertEquals(outcome, service.deleteAccount())
            assertEquals("$outcome", expectedClears, clears)
            assertTrue(service.isSignedIn())
        }
    }
}
