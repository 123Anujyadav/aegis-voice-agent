package com.callscreen.feature.onboarding

import android.app.Activity
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.callscreen.core.auth.GoogleSignInOutcome
import com.callscreen.core.network.identity.IdentityError
import dagger.hilt.android.lifecycle.HiltViewModel
import javax.inject.Inject
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/**
 * What the "Continue with Google" step needs from the identity flow
 * (ADR-0035). The app binds it to core:auth's IdentityAuthenticator and
 * Credential Manager. [isConfigured] is false in a build with no identity
 * server or no Google client id: sign-in is then unavailable, honestly,
 * and nothing is asked of Google or any server.
 */
public interface GoogleSignInService {
    public val isConfigured: Boolean

    /**
     * Signs in with a Google account chosen on [activity]'s Credential
     * Manager sheet. The activity is used for this one call and never kept.
     */
    public suspend fun signIn(activity: Activity): GoogleSignInOutcome

    /**
     * Signs out the session already on this phone (owner decision of
     * 2026-11-20: the existing session is never replaced; the person is told
     * and offered an explicit sign-out). True once this phone is signed out.
     */
    public suspend fun signOut(): Boolean
}

public enum class GoogleSignInStep {
    READY,
    SIGNING_IN,
    SIGNED_IN,

    /**
     * A session is already on this phone. It is kept (never replaced); the
     * screen says so and offers to continue with it or to sign out.
     */
    ALREADY_SIGNED_IN,

    /** Signing out the existing session, at the person's request. */
    SIGNING_OUT,
}

/** A message for the user. It never carries a token, an email or server text. */
public enum class GoogleSignInMessage {
    NOT_CONFIGURED,

    /** No Google account on the phone: Credential Manager offers to add one. */
    NO_GOOGLE_ACCOUNT,

    /** Google sign-in cannot run on this phone now (Play services missing or outdated). */
    GOOGLE_UNAVAILABLE,

    /** The server refused this account (one answer for every reason; owner decision 5). */
    REFUSED,
    OFFLINE,
    SERVICE_UNAVAILABLE,
    COULD_NOT_SAVE,
    UNEXPECTED,
}

public data class GoogleSignInState(
    val step: GoogleSignInStep = GoogleSignInStep.READY,
    val message: GoogleSignInMessage? = null,
    /** True once the screen has navigated on after SIGNED_IN, so it never navigates twice. */
    val signedInHandled: Boolean = false,
)

/**
 * The "Continue with Google" step. A tap while a sign-in is in flight is
 * ignored, so a double tap opens one Google sheet and sends one request.
 * Every new attempt asks Google again (a new nonce, a new token): an ID token
 * is never sent twice (A1, L1).
 */
@HiltViewModel
public class GoogleSignInViewModel @Inject constructor(
    private val service: GoogleSignInService,
) : ViewModel() {

    private val mutable = MutableStateFlow(
        GoogleSignInState(message = if (service.isConfigured) null else GoogleSignInMessage.NOT_CONFIGURED),
    )
    public val state: StateFlow<GoogleSignInState> = mutable.asStateFlow()

    /** Starts a sign-in on [activity]'s Credential Manager sheet. */
    public fun signIn(activity: Activity) {
        if (!service.isConfigured || mutable.value.step != GoogleSignInStep.READY) return
        mutable.update { it.copy(step = GoogleSignInStep.SIGNING_IN, message = null) }
        viewModelScope.launch {
            val outcome = try {
                service.signIn(activity)
            } catch (e: CancellationException) {
                // This ViewModel's own end stops here; any other cancellation (a timeout,
                // a provider's) is a failed attempt, not a spinner left on (A4 review L7).
                currentCoroutineContext().ensureActive()
                null
            } catch (e: Exception) {
                null
            }
            mutable.update { apply(it, outcome) }
        }
    }

    /** Continues onboarding with the session already on this phone. */
    public fun continueWithExistingSession() {
        mutable.update { if (it.step == GoogleSignInStep.ALREADY_SIGNED_IN) it.copy(step = GoogleSignInStep.SIGNED_IN, message = null) else it }
    }

    /**
     * Signs out the session already on this phone, then offers Google sign-in
     * again. Signing out always signs this phone out (owner decision Q2); if
     * it fails anyway, the existing session is still shown, with a message.
     */
    public fun signOutExistingSession() {
        if (mutable.value.step != GoogleSignInStep.ALREADY_SIGNED_IN) return
        mutable.update { it.copy(step = GoogleSignInStep.SIGNING_OUT, message = null) }
        viewModelScope.launch {
            val signedOut = try {
                service.signOut()
            } catch (e: CancellationException) {
                currentCoroutineContext().ensureActive()
                false
            } catch (e: Exception) {
                false
            }
            mutable.update {
                if (signedOut) {
                    it.copy(step = GoogleSignInStep.READY, message = null)
                } else {
                    it.copy(step = GoogleSignInStep.ALREADY_SIGNED_IN, message = GoogleSignInMessage.UNEXPECTED)
                }
            }
        }
    }

    /**
     * Records that the screen navigated on after [GoogleSignInStep.SIGNED_IN].
     * The ViewModel outlives a rotation or a return to this destination, and
     * this keeps either from navigating a second time.
     */
    public fun onSignedInHandled() {
        mutable.update { it.copy(signedInHandled = true) }
    }

    private fun apply(state: GoogleSignInState, outcome: GoogleSignInOutcome?): GoogleSignInState = when (outcome) {
        GoogleSignInOutcome.SignedIn -> state.copy(step = GoogleSignInStep.SIGNED_IN, message = null)
        // A session already on this phone: it is kept, never replaced, and the
        // screen says so (owner decision of 2026-11-20).
        GoogleSignInOutcome.AlreadySignedIn -> state.copy(step = GoogleSignInStep.ALREADY_SIGNED_IN, message = null)
        // Closing the sheet is a choice, not an error: back to the button, no message.
        GoogleSignInOutcome.Cancelled -> state.copy(step = GoogleSignInStep.READY, message = null)
        else -> state.copy(step = GoogleSignInStep.READY, message = messageFor(outcome))
    }

    internal companion object {
        fun messageFor(outcome: GoogleSignInOutcome?): GoogleSignInMessage = when (outcome) {
            GoogleSignInOutcome.NotConfigured -> GoogleSignInMessage.NOT_CONFIGURED
            GoogleSignInOutcome.NoGoogleAccount -> GoogleSignInMessage.NO_GOOGLE_ACCOUNT
            GoogleSignInOutcome.CredentialUnavailable -> GoogleSignInMessage.GOOGLE_UNAVAILABLE
            GoogleSignInOutcome.Refused -> GoogleSignInMessage.REFUSED
            GoogleSignInOutcome.Unavailable -> GoogleSignInMessage.SERVICE_UNAVAILABLE
            GoogleSignInOutcome.StorageFailed -> GoogleSignInMessage.COULD_NOT_SAVE
            is GoogleSignInOutcome.Failed -> when (outcome.error) {
                IdentityError.Network -> GoogleSignInMessage.OFFLINE
                IdentityError.TemporarilyUnavailable, IdentityError.SignInUnavailable -> GoogleSignInMessage.SERVICE_UNAVAILABLE
                IdentityError.SignInRefused -> GoogleSignInMessage.REFUSED
                else -> GoogleSignInMessage.UNEXPECTED
            }
            GoogleSignInOutcome.SignedIn, GoogleSignInOutcome.AlreadySignedIn, GoogleSignInOutcome.Cancelled, null ->
                GoogleSignInMessage.UNEXPECTED
        }
    }
}
