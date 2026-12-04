package com.callscreen.feature.settings

import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.callscreen.core.auth.RevokeAllOutcome
import com.callscreen.core.auth.SignOutOutcome
import com.callscreen.core.network.identity.IdentityError
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/**
 * What Settings needs to sign out (OD-14 option B; ADR-0035 D35.9). The app
 * binds it to core:auth's IdentityAuthenticator. When it succeeds, the
 * session's own state takes the app to the signed-out notice (A73); this
 * screen only asks, confirms and reports a failure.
 */
public interface SignOutService {
    /** Whether a session is stored on this phone. False when sign-in is unavailable in this build. */
    public suspend fun isSignedIn(): Boolean

    /** Signs out on this phone (always, owner decision Q2), telling the server when it can. */
    public suspend fun signOut(): SignOutOutcome

    /** Signs out every session of the account; this phone's is kept unless the server confirms (Q2). */
    public suspend fun signOutEverywhere(): RevokeAllOutcome

    /** A build with no identity server, or a test hosting Settings on its own: nothing to sign out of. */
    public object None : SignOutService {
        override suspend fun isSignedIn(): Boolean = false
        override suspend fun signOut(): SignOutOutcome = SignOutOutcome.NotSignedIn
        override suspend fun signOutEverywhere(): RevokeAllOutcome = RevokeAllOutcome.NotSignedIn
    }
}

public enum class SignOutStep {
    /** Finding out whether this phone is signed in. Nothing is shown yet. */
    CHECKING,

    /** Not signed in (or sign-in unavailable): no sign-out actions are offered. */
    NOT_SIGNED_IN,
    READY,
    CONFIRMING_SIGN_OUT,
    CONFIRMING_EVERYWHERE,
    SIGNING_OUT,
    SIGNING_OUT_EVERYWHERE,
}

/** Why signing out of every device did not happen. This phone is still signed in either way. */
public enum class SignOutMessage {
    EVERYWHERE_OFFLINE,
    EVERYWHERE_NOT_CONFIRMED,
    UNEXPECTED,
}

public data class SignOutState(
    val step: SignOutStep = SignOutStep.CHECKING,
    val message: SignOutMessage? = null,
)

/**
 * Sign out and sign out of all devices, each behind a confirmation. A
 * confirmation only acts once, so a double tap sends one request. Signing
 * out can take up to about 20 seconds when the server is hard to reach
 * (A2's retry deadline), so the screen shows progress until it ends.
 */
public class SignOutViewModel(private val service: SignOutService) : ViewModel() {

    private val mutable = MutableStateFlow(SignOutState())
    public val state: StateFlow<SignOutState> = mutable.asStateFlow()

    init {
        refresh()
    }

    /** Rechecks whether this phone is signed in (on each return to Settings). Ignored mid-action. */
    public fun refresh() {
        val step = mutable.value.step
        if (step != SignOutStep.CHECKING && step != SignOutStep.NOT_SIGNED_IN && step != SignOutStep.READY) return
        viewModelScope.launch {
            val signedIn = try {
                service.isSignedIn()
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                false
            }
            mutable.update {
                if (it.step == SignOutStep.CHECKING || it.step == SignOutStep.NOT_SIGNED_IN || it.step == SignOutStep.READY) {
                    it.copy(step = if (signedIn) SignOutStep.READY else SignOutStep.NOT_SIGNED_IN, message = if (signedIn) it.message else null)
                } else {
                    it
                }
            }
        }
    }

    public fun requestSignOut() {
        mutable.update { if (it.step == SignOutStep.READY) it.copy(step = SignOutStep.CONFIRMING_SIGN_OUT, message = null) else it }
    }

    public fun requestSignOutEverywhere() {
        mutable.update { if (it.step == SignOutStep.READY) it.copy(step = SignOutStep.CONFIRMING_EVERYWHERE, message = null) else it }
    }

    public fun cancel() {
        mutable.update {
            if (it.step == SignOutStep.CONFIRMING_SIGN_OUT || it.step == SignOutStep.CONFIRMING_EVERYWHERE) it.copy(step = SignOutStep.READY) else it
        }
    }

    public fun confirm() {
        when (mutable.value.step) {
            SignOutStep.CONFIRMING_SIGN_OUT -> {
                mutable.update { it.copy(step = SignOutStep.SIGNING_OUT) }
                viewModelScope.launch {
                    val outcome = attempt { service.signOut() }
                    // Signed out (confirmed or not) or already signed out: the phone has no
                    // session, and the session's state takes the app to the notice.
                    mutable.update {
                        if (outcome == null) it.copy(step = SignOutStep.READY, message = SignOutMessage.UNEXPECTED) else it.copy(step = SignOutStep.NOT_SIGNED_IN)
                    }
                }
            }
            SignOutStep.CONFIRMING_EVERYWHERE -> {
                mutable.update { it.copy(step = SignOutStep.SIGNING_OUT_EVERYWHERE) }
                viewModelScope.launch {
                    val outcome = attempt { service.signOutEverywhere() }
                    mutable.update { afterEverywhere(it, outcome) }
                }
            }
            else -> Unit
        }
    }

    private suspend fun <T> attempt(block: suspend () -> T): T? = try {
        block()
    } catch (e: CancellationException) {
        // This ViewModel's own end stops here; any other cancellation is a failed
        // attempt, not progress left showing (A4 review L7).
        currentCoroutineContext().ensureActive()
        null
    } catch (e: Exception) {
        null
    }

    private fun afterEverywhere(state: SignOutState, outcome: RevokeAllOutcome?): SignOutState = when (outcome) {
        // The session is gone from this phone; the notice follows from its state.
        RevokeAllOutcome.SignedOutEverywhere, RevokeAllOutcome.SessionEnded, RevokeAllOutcome.NotSignedIn ->
            state.copy(step = SignOutStep.NOT_SIGNED_IN, message = null)
        // Not confirmed: this phone is still signed in, and it says so (owner decision Q2).
        is RevokeAllOutcome.Failed -> state.copy(step = SignOutStep.READY, message = messageFor(outcome.error))
        null -> state.copy(step = SignOutStep.READY, message = SignOutMessage.UNEXPECTED)
    }

    internal companion object {
        fun messageFor(error: IdentityError): SignOutMessage =
            if (error == IdentityError.Network) SignOutMessage.EVERYWHERE_OFFLINE else SignOutMessage.EVERYWHERE_NOT_CONFIRMED
    }
}
