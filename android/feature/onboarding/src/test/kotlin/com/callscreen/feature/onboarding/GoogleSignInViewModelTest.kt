package com.callscreen.feature.onboarding

import android.app.Activity
import com.callscreen.core.auth.GoogleSignInOutcome
import com.callscreen.core.network.identity.IdentityError
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/** "Continue with Google" (A02g, ADR-0035): the ViewModel over a fake service. */
@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class GoogleSignInViewModelTest {

    private val dispatcher = StandardTestDispatcher()

    @Before
    fun setUp() = Dispatchers.setMain(dispatcher)

    @After
    fun tearDown() = Dispatchers.resetMain()

    private fun activity(): Activity = Robolectric.buildActivity(Activity::class.java).setup().get()

    private class FakeService(
        override val isConfigured: Boolean = true,
        var outcome: GoogleSignInOutcome = GoogleSignInOutcome.SignedIn,
    ) : GoogleSignInService {
        val activities = mutableListOf<Activity>()
        var gate: CompletableDeferred<Unit>? = null
        var throws = false
        var cancels = false
        var signOuts = 0
        var signOutResult = true

        override suspend fun signOut(): Boolean {
            signOuts++
            return signOutResult
        }

        override suspend fun signIn(activity: Activity): GoogleSignInOutcome {
            activities += activity
            gate?.await()
            if (cancels) throw CancellationException("a timeout inside the service")
            if (throws) throw IllegalStateException("boom")
            return outcome
        }
    }

    // -------------------------------------------------------------------------
    // ViewModel
    // -------------------------------------------------------------------------

    @Test
    fun signingInGoesOnceToSignedInWithTheActivityOfTheTap() = runTest(dispatcher) {
        val service = FakeService().apply { gate = CompletableDeferred() }
        val vm = GoogleSignInViewModel(service)
        val activity = activity()
        vm.signIn(activity)
        vm.signIn(activity) // a double tap: one Google sheet, one request
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.SIGNING_IN, vm.state.value.step)
        service.gate!!.complete(Unit)
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.SIGNED_IN, vm.state.value.step)
        assertEquals(1, service.activities.size)
        assertSame(activity, service.activities.single())
        assertFalse(vm.state.value.signedInHandled)
        vm.onSignedInHandled()
        assertTrue(vm.state.value.signedInHandled)
        vm.signIn(activity) // already signed in: nothing more is asked
        advanceUntilIdle()
        assertEquals(1, service.activities.size)
    }

    // Owner decision of 2026-11-20: an existing session is never replaced; its
    // state is said, and an explicit sign-out is offered.
    @Test
    fun aSessionAlreadyOnThePhoneIsShownAndKeptUntilTheChoice() = runTest(dispatcher) {
        val service = FakeService(outcome = GoogleSignInOutcome.AlreadySignedIn)
        val vm = GoogleSignInViewModel(service)
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.ALREADY_SIGNED_IN, vm.state.value.step)
        assertEquals(null, vm.state.value.message)
        vm.signIn(activity()) // no new sign-in from this state
        advanceUntilIdle()
        assertEquals(1, service.activities.size)
        vm.continueWithExistingSession()
        assertEquals(GoogleSignInStep.SIGNED_IN, vm.state.value.step)
        assertEquals(0, service.signOuts)
    }

    @Test
    fun signingOutTheExistingSessionOffersGoogleSignInAgain() = runTest(dispatcher) {
        val service = FakeService(outcome = GoogleSignInOutcome.AlreadySignedIn)
        val vm = GoogleSignInViewModel(service)
        vm.signIn(activity())
        advanceUntilIdle()
        vm.signOutExistingSession()
        assertEquals(GoogleSignInStep.SIGNING_OUT, vm.state.value.step)
        vm.signOutExistingSession() // a double tap signs out once
        advanceUntilIdle()
        assertEquals(1, service.signOuts)
        assertEquals(GoogleSignInStep.READY, vm.state.value.step)
        assertEquals(null, vm.state.value.message)
        service.outcome = GoogleSignInOutcome.SignedIn
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.SIGNED_IN, vm.state.value.step)
    }

    @Test
    fun aSignOutThatDoesNotSignOutKeepsTheExistingSessionShown() = runTest(dispatcher) {
        val service = FakeService(outcome = GoogleSignInOutcome.AlreadySignedIn).apply { signOutResult = false }
        val vm = GoogleSignInViewModel(service)
        vm.signIn(activity())
        advanceUntilIdle()
        vm.signOutExistingSession()
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.ALREADY_SIGNED_IN, vm.state.value.step)
        assertEquals(GoogleSignInMessage.UNEXPECTED, vm.state.value.message)
    }

    @Test
    fun theChoicesDoNothingOutsideTheExistingSessionState() = runTest(dispatcher) {
        val service = FakeService()
        val vm = GoogleSignInViewModel(service)
        vm.continueWithExistingSession()
        vm.signOutExistingSession()
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.READY, vm.state.value.step)
        assertEquals(0, service.signOuts)
    }

    @Test
    fun closingTheGoogleSheetIsNotAnError() = runTest(dispatcher) {
        val service = FakeService(outcome = GoogleSignInOutcome.Cancelled)
        val vm = GoogleSignInViewModel(service)
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(GoogleSignInState(), vm.state.value)
        vm.signIn(activity()) // and it can be tried again, asking Google anew
        advanceUntilIdle()
        assertEquals(2, service.activities.size)
    }

    @Test
    fun everyFailureHasItsMessageAndCanBeRetried() = runTest(dispatcher) {
        val cases = mapOf(
            GoogleSignInOutcome.NotConfigured to GoogleSignInMessage.NOT_CONFIGURED,
            GoogleSignInOutcome.NoGoogleAccount to GoogleSignInMessage.NO_GOOGLE_ACCOUNT,
            GoogleSignInOutcome.CredentialUnavailable to GoogleSignInMessage.GOOGLE_UNAVAILABLE,
            GoogleSignInOutcome.Refused to GoogleSignInMessage.REFUSED,
            GoogleSignInOutcome.Unavailable to GoogleSignInMessage.SERVICE_UNAVAILABLE,
            GoogleSignInOutcome.StorageFailed to GoogleSignInMessage.COULD_NOT_SAVE,
            GoogleSignInOutcome.Failed(IdentityError.Network) to GoogleSignInMessage.OFFLINE,
            GoogleSignInOutcome.Failed(IdentityError.TemporarilyUnavailable) to GoogleSignInMessage.SERVICE_UNAVAILABLE,
            GoogleSignInOutcome.Failed(IdentityError.SignInUnavailable) to GoogleSignInMessage.SERVICE_UNAVAILABLE,
            GoogleSignInOutcome.Failed(IdentityError.SignInRefused) to GoogleSignInMessage.REFUSED,
            GoogleSignInOutcome.Failed(IdentityError.InvalidDeviceProof) to GoogleSignInMessage.UNEXPECTED,
            GoogleSignInOutcome.Failed(IdentityError.UnexpectedResponse(500)) to GoogleSignInMessage.UNEXPECTED,
        )
        for ((outcome, message) in cases) {
            val service = FakeService(outcome = outcome)
            val vm = GoogleSignInViewModel(service)
            vm.signIn(activity())
            advanceUntilIdle()
            assertEquals("$outcome", GoogleSignInStep.READY, vm.state.value.step)
            assertEquals("$outcome", message, vm.state.value.message)
            // Each retry asks Google again: a token is never resent (A1 L1).
            service.outcome = GoogleSignInOutcome.SignedIn
            vm.signIn(activity())
            advanceUntilIdle()
            assertEquals("$outcome", GoogleSignInStep.SIGNED_IN, vm.state.value.step)
            assertNull(vm.state.value.message)
        }
    }

    @Test
    fun anExceptionIsReportedNotThrown() = runTest(dispatcher) {
        val vm = GoogleSignInViewModel(FakeService().apply { throws = true })
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.READY, vm.state.value.step)
        assertEquals(GoogleSignInMessage.UNEXPECTED, vm.state.value.message)
    }

    @Test
    fun aCancellationFromInsideTheServiceDoesNotLeaveTheSpinner() = runTest(dispatcher) {
        val vm = GoogleSignInViewModel(FakeService().apply { cancels = true })
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(GoogleSignInStep.READY, vm.state.value.step)
        assertEquals(GoogleSignInMessage.UNEXPECTED, vm.state.value.message)
    }

    @Test
    fun withoutGoogleSignInNothingIsAsked() = runTest(dispatcher) {
        val service = FakeService(isConfigured = false)
        val vm = GoogleSignInViewModel(service)
        assertEquals(GoogleSignInMessage.NOT_CONFIGURED, vm.state.value.message)
        vm.signIn(activity())
        advanceUntilIdle()
        assertEquals(0, service.activities.size)
        assertEquals(GoogleSignInStep.READY, vm.state.value.step)
    }
}
