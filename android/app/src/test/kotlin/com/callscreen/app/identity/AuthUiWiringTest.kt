package com.callscreen.app.identity

import android.app.Activity
import android.app.Application
import com.callscreen.app.di.GoogleSignInGraph
import com.callscreen.app.di.googleSignInService
import com.callscreen.app.session.AccountSignOut
import com.callscreen.app.session.outliving
import com.callscreen.core.auth.GoogleCredentialSource
import com.callscreen.core.auth.GoogleSignInOutcome
import com.callscreen.core.auth.RevokeAllOutcome
import com.callscreen.core.auth.SessionEndCause
import com.callscreen.core.auth.SessionState
import com.callscreen.core.auth.SignOutOutcome
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/**
 * A4's app wiring: when "Continue with Google" is on, which credential source
 * it uses, when Credential Manager's state is cleared after a lost session,
 * and Settings' sign-out without an identity server.
 */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class AuthUiWiringTest {

    private val clientId = "123456789012-abcdefghijklmnopqrstuvwxyz012345.apps.googleusercontent.com"

    private fun activity(): Activity = Robolectric.buildActivity(Activity::class.java).setup().get()

    private fun graph(onClear: () -> Unit = {}) = GoogleSignInGraph(clientId, CredentialStateClearer({ onClear() }))

    @Test
    fun googleSignInNeedsBothAnIdentityServerAndAClientId() = runBlocking {
        var asked = 0
        val signIn: suspend (GoogleCredentialSource) -> GoogleSignInOutcome = { asked++; GoogleSignInOutcome.SignedIn }

        val noServer = googleSignInService(null, graph())
        assertFalse(noServer.isConfigured)
        assertEquals(GoogleSignInOutcome.NotConfigured, noServer.signIn(activity()))

        val noClientId = googleSignInService(signIn, GoogleSignInGraph(null, null))
        assertFalse("identity alone must not turn Google sign-in on", noClientId.isConfigured)
        assertEquals(GoogleSignInOutcome.NotConfigured, noClientId.signIn(activity()))
        assertEquals("nothing was asked without both", 0, asked)

        val on = googleSignInService(signIn, graph())
        assertTrue(on.isConfigured)
        assertEquals(GoogleSignInOutcome.SignedIn, on.signIn(activity()))
        assertEquals(1, asked)
    }

    @Test
    fun theSignInUsesCredentialManagerOverTheTappedActivity() = runBlocking {
        var source: GoogleCredentialSource? = null
        val on = googleSignInService({ source = it; GoogleSignInOutcome.Cancelled }, graph())
        assertEquals(GoogleSignInOutcome.Cancelled, on.signIn(activity()))
        assertTrue("$source", source is CredentialManagerGoogleSource)
    }

    @Test
    fun aLostSessionIsClearedOnlyWhenNoSignOutOrDeletionDidIt() {
        val signedIn = SessionState.SignedIn
        fun out(cause: SessionEndCause) = SessionState.SignedOut(cause)
        // The server ended it, or the stored session could not be read or kept.
        for (cause in listOf(SessionEndCause.SESSION_ENDED, SessionEndCause.STORED_SESSION_UNRECOVERABLE, SessionEndCause.STORAGE_FAILED)) {
            assertTrue("$cause", GoogleSignInGraph.sessionLost(signedIn, out(cause)))
            assertTrue("$cause from unknown", GoogleSignInGraph.sessionLost(SessionState.Unknown, out(cause)))
            assertFalse("$cause repeated", GoogleSignInGraph.sessionLost(out(cause), out(cause)))
        }
        // Signing out and deletion clear it themselves (A3); never signed in has nothing to clear.
        for (cause in listOf(
            SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE, SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE_UNCONFIRMED,
            SessionEndCause.SIGNED_OUT_EVERYWHERE, SessionEndCause.ACCOUNT_DELETED, SessionEndCause.NOT_SIGNED_IN,
        )) {
            assertFalse("$cause", GoogleSignInGraph.sessionLost(signedIn, out(cause)))
        }
        assertFalse(GoogleSignInGraph.sessionLost(out(SessionEndCause.NOT_SIGNED_IN), signedIn))
    }

    @Test
    fun theWatcherClearsOnceWhenTheServerEndsTheSession() = runTest(StandardTestDispatcher()) {
        var clears = 0
        val state = MutableStateFlow<SessionState>(SessionState.SignedIn)
        val job = graph { clears++ }.clearOnSessionLoss(state, this)
        advanceUntilIdle()
        assertEquals("the current state is not a change", 0, clears)
        state.value = SessionState.SignedOut(SessionEndCause.SESSION_ENDED)
        advanceUntilIdle()
        assertEquals(1, clears)
        state.value = SessionState.SignedIn
        advanceUntilIdle()
        state.value = SessionState.SignedOut(SessionEndCause.SIGNED_OUT_ON_THIS_DEVICE)
        advanceUntilIdle()
        assertEquals("sign-out clears through its own hook, not here", 1, clears)
        job!!.cancel()
    }

    @Test
    fun aChangeBeforeTheWatcherRunsStillCounts() = runTest(StandardTestDispatcher()) {
        // The store is found unreadable while the watcher is only scheduled (review L4a).
        var clears = 0
        val state = MutableStateFlow<SessionState>(SessionState.Unknown)
        val job = graph { clears++ }.clearOnSessionLoss(state, this)
        state.value = SessionState.SignedOut(SessionEndCause.STORED_SESSION_UNRECOVERABLE)
        advanceUntilIdle()
        assertEquals(1, clears)
        job!!.cancel()
    }

    @Test
    fun aConfirmedSignOutOutlivesTheScreenThatAskedForIt() = runTest(StandardTestDispatcher()) {
        // The screen's coroutine is cancelled mid-way (review M1): the work still finishes.
        val appScope = TestScope(testScheduler)
        val gate = CompletableDeferred<Unit>()
        var finished = false
        val caller = launch { appScope.outliving { gate.await(); finished = true } }
        advanceUntilIdle()
        caller.cancel()
        gate.complete(Unit)
        advanceUntilIdle()
        appScope.advanceUntilIdle()
        assertTrue("the sign-out was abandoned with its screen", finished)
    }

    @Test
    fun withoutGoogleSignInNothingWatches() {
        val scope = TestScope()
        assertNull(GoogleSignInGraph(null, null).clearOnSessionLoss(MutableStateFlow(SessionState.SignedIn), scope))
    }

    @Test
    fun signOutWithoutAnIdentityServerHasNothingToDo() = runBlocking {
        val none = AccountSignOut(CoroutineScope(Dispatchers.Unconfined), Dispatchers.Unconfined) { null }
        assertFalse(none.isSignedIn())
        assertEquals(SignOutOutcome.NotSignedIn, none.signOut())
        assertEquals(RevokeAllOutcome.NotSignedIn, none.signOutEverywhere())
    }
}
