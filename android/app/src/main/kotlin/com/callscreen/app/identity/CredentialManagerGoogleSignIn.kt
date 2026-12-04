package com.callscreen.app.identity

import android.annotation.SuppressLint
import android.app.Activity
import android.content.Context
import androidx.credentials.ClearCredentialStateRequest
import androidx.credentials.Credential
import androidx.credentials.CredentialManager
import androidx.credentials.CustomCredential
import androidx.credentials.GetCredentialRequest
import androidx.credentials.exceptions.GetCredentialCancellationException
import androidx.credentials.exceptions.GetCredentialException
import androidx.credentials.exceptions.NoCredentialException
import com.callscreen.core.auth.GoogleCredentialResult
import com.callscreen.core.auth.GoogleCredentialSource
import com.google.android.libraries.identity.googleid.GetSignInWithGoogleOption
import com.google.android.libraries.identity.googleid.GoogleIdTokenCredential
import com.google.android.libraries.identity.googleid.GoogleIdTokenParsingException
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull

/*
 * Google sign-in through Android Credential Manager (ADR-0035, ADR-0036): the
 * real GoogleCredentialSource, and clearing Credential Manager's state when
 * the session ends. Only the ID token is taken from Google's answer; the
 * email, name and photo it also carries are never read, kept or logged.
 */

/** Asks Credential Manager for a credential; a seam, so the mapping is testable without Play services. */
internal fun interface CredentialRequester {
    /** Throws [GetCredentialException] as Credential Manager does. */
    suspend fun get(request: GetCredentialRequest): Credential
}

/**
 * Google ID tokens from the "Sign in with Google" sheet, for the server
 * (web) client [serverClientId]. [requester] must be bound to the current
 * Activity: Credential Manager shows its sheet over it.
 */
internal class CredentialManagerGoogleSource(
    private val serverClientId: String,
    private val requester: CredentialRequester,
) : GoogleCredentialSource {

    // Lint's CredentialManagerSignInWithGoogle check asks that the answer be
    // handled with GoogleIdTokenCredential's types. It is (both types, below;
    // theSignInWithGoogleButtonsCredentialTypeIsAcceptedToo), but the check
    // does not see Kotlin's companion-object references, so it is suppressed
    // here only, as a verified false positive.
    @SuppressLint("CredentialManagerSignInWithGoogle")
    override suspend fun idToken(nonce: String): GoogleCredentialResult {
        // The explicit "Sign in with Google" option: the person pressed the
        // button, so every Google account on the phone is offered, and none is
        // chosen without them. The nonce binds the token to this device's key.
        val option = GetSignInWithGoogleOption.Builder(serverClientId).setNonce(nonce).build()
        val request = GetCredentialRequest.Builder().addCredentialOption(option).build()
        val credential = try {
            requester.get(request)
        } catch (e: GetCredentialCancellationException) {
            return GoogleCredentialResult.Cancelled
        } catch (e: NoCredentialException) {
            return GoogleCredentialResult.NoCredential
        } catch (e: GetCredentialException) {
            // Play services missing or outdated, the request interrupted, or an
            // error Credential Manager does not name. Nothing was sent anywhere.
            return GoogleCredentialResult.Unavailable
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            // Anything else a provider or the platform throws: still not a crash.
            return GoogleCredentialResult.Unavailable
        }
        // Only a Google ID token credential is accepted; anything else
        // Credential Manager might return is not a Google sign-in. The
        // "Sign in with Google" option may answer with either type
        // (developer.android.com/identity/sign-in/credential-manager-siwg).
        if (credential !is CustomCredential || credential.type !in GOOGLE_ID_TOKEN_TYPES) {
            return GoogleCredentialResult.Unavailable
        }
        return idTokenIn(credential)
    }

    /** The ID token in a Google ID token credential; only the token is read. */
    private fun idTokenIn(credential: CustomCredential): GoogleCredentialResult = try {
        val token = GoogleIdTokenCredential.createFrom(credential.data).idToken
        if (token.isEmpty()) GoogleCredentialResult.Unavailable else GoogleCredentialResult.Token(token)
    } catch (e: GoogleIdTokenParsingException) {
        GoogleCredentialResult.Unavailable
    } catch (e: IllegalArgumentException) {
        // createFrom reports bad data as GoogleIdTokenParsingException, but
        // googleid's builder throws this for a token not shaped like a JWT;
        // whatever the path, a bad answer is never a crash.
        GoogleCredentialResult.Unavailable
    }

    internal companion object {
        private val GOOGLE_ID_TOKEN_TYPES = setOf(
            GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_CREDENTIAL,
            GoogleIdTokenCredential.TYPE_GOOGLE_ID_TOKEN_SIWG_CREDENTIAL,
        )

        /**
         * A requester bound to [activity], through the platform's Credential
         * Manager. An Activity, not any Context: the sheet is shown over it.
         */
        fun requester(activity: Activity): CredentialRequester {
            val manager = CredentialManager.create(activity)
            return CredentialRequester { request -> manager.getCredential(activity, request).credential }
        }
    }
}

/**
 * Clears Credential Manager's state (ADR-0035: on sign-out), so the next
 * person to sign in on this phone is offered the account chooser rather than
 * the previous account. Best effort: Play services may be missing or slow,
 * and the phone is signed out whatever this does, so it gives up after
 * [timeoutMillis] and never throws. It runs to that bound even if the caller
 * is cancelled meanwhile (a screen closed after the server confirmed a
 * sign-out), so the clearing is not lost with the screen.
 */
internal class CredentialStateClearer(
    private val clearState: suspend () -> Unit,
    private val timeoutMillis: Long = CLEAR_TIMEOUT_MILLIS,
) {
    /** True when Credential Manager confirmed the state was cleared. */
    suspend fun clear(): Boolean = withContext(NonCancellable) {
        try {
            withTimeoutOrNull(timeoutMillis) { clearState() } != null
        } catch (e: Exception) {
            // Including a CancellationException thrown by the provider itself:
            // the caller's own cancellation cannot reach this block.
            false
        }
    }

    internal companion object {
        const val CLEAR_TIMEOUT_MILLIS: Long = 5_000

        /** Clears through the platform's Credential Manager (the application context is enough). */
        fun of(context: Context): CredentialStateClearer {
            val manager = CredentialManager.create(context.applicationContext)
            return CredentialStateClearer({ manager.clearCredentialState(ClearCredentialStateRequest()) })
        }
    }
}
