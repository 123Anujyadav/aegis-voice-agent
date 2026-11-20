package com.callscreen.feature.settings

import com.callscreen.core.auth.RevokeAllOutcome
import com.callscreen.core.auth.SignOutOutcome
import com.callscreen.core.network.identity.IdentityError
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.jupiter.api.AfterEach
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Assertions.assertNull
import org.junit.jupiter.api.BeforeEach
import org.junit.jupiter.api.DisplayName
import org.junit.jupiter.api.Test

@OptIn(ExperimentalCoroutinesApi::class)
@DisplayName("Sign out (A51)")
class SignOutViewModelTest {

    private val dispatcher = StandardTestDispatcher()

    private class FakeService(
        var signedIn: Boolean = true,
        var signOutOutcome: SignOutOutcome = SignOutOutcome.SignedOut(serverConfirmed = true),
        var everywhereOutcome: RevokeAllOutcome = RevokeAllOutcome.SignedOutEverywhere,
    ) : SignOutService {
        var signOuts = 0
        var everywheres = 0
        var gate: CompletableDeferred<Unit>? = null
        var fails = false

        /** The service itself throws a cancellation (a timeout inside it), not this ViewModel's end. */
        var cancels = false

        override suspend fun isSignedIn(): Boolean {
            if (fails) throw IllegalStateException("unreadable session file")
            return signedIn
        }

        override suspend fun signOut(): SignOutOutcome {
            signOuts++
            gate?.await()
            if (fails) throw IllegalStateException("boom")
            return signOutOutcome
        }

        override suspend fun signOutEverywhere(): RevokeAllOutcome {
            everywheres++
            gate?.await()
            if (cancels) throw CancellationException("a timeout inside the service")
            if (fails) throw IllegalStateException("boom")
            return everywhereOutcome
        }
    }

    @BeforeEach
    fun setUp() = Dispatchers.setMain(dispatcher)

    @AfterEach
    fun tearDown() = Dispatchers.resetMain()

    private fun TestScope.ready(service: FakeService): SignOutViewModel =
        SignOutViewModel(service).also { advanceUntilIdle() }

    @Test
    @DisplayName("signed in: the actions are offered; not signed in, unreadable or no server: none")
    fun offeredOnlyWhenSignedIn() = runTest(dispatcher) {
        assertEquals(SignOutStep.READY, ready(FakeService()).state.value.step)
        assertEquals(SignOutStep.NOT_SIGNED_IN, ready(FakeService(signedIn = false)).state.value.step)
        assertEquals(SignOutStep.NOT_SIGNED_IN, ready(FakeService().apply { fails = true }).state.value.step)
        assertEquals(SignOutStep.NOT_SIGNED_IN, SignOutViewModel(SignOutService.None).also { advanceUntilIdle() }.state.value.step)
    }

    @Test
    @DisplayName("sign out asks first; cancelling sends nothing")
    fun signOutConfirms() = runTest(dispatcher) {
        val service = FakeService()
        val vm = ready(service)
        vm.requestSignOut()
        assertEquals(SignOutStep.CONFIRMING_SIGN_OUT, vm.state.value.step)
        vm.cancel()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        advanceUntilIdle()
        assertEquals(0, service.signOuts)
    }

    @Test
    @DisplayName("a confirmed sign-out is sent once, shows progress, and ends signed out whether or not the server confirmed")
    fun signOutOnce() = runTest(dispatcher) {
        for (outcome in listOf(SignOutOutcome.SignedOut(serverConfirmed = true), SignOutOutcome.SignedOut(serverConfirmed = false), SignOutOutcome.NotSignedIn)) {
            val service = FakeService(signOutOutcome = outcome).apply { gate = CompletableDeferred() }
            val vm = ready(service)
            vm.requestSignOut()
            vm.confirm()
            vm.confirm() // a double tap
            advanceUntilIdle()
            assertEquals(SignOutStep.SIGNING_OUT, vm.state.value.step, "$outcome")
            vm.requestSignOutEverywhere() // ignored while signing out
            assertEquals(SignOutStep.SIGNING_OUT, vm.state.value.step)
            service.gate!!.complete(Unit)
            advanceUntilIdle()
            assertEquals(SignOutStep.NOT_SIGNED_IN, vm.state.value.step, "$outcome")
            assertEquals(1, service.signOuts, "$outcome")
            assertNull(vm.state.value.message)
        }
    }

    @Test
    @DisplayName("signing out of all devices: confirmed by the server, the phone is signed out")
    fun everywhereConfirmed() = runTest(dispatcher) {
        for (outcome in listOf(RevokeAllOutcome.SignedOutEverywhere, RevokeAllOutcome.SessionEnded, RevokeAllOutcome.NotSignedIn)) {
            val service = FakeService(everywhereOutcome = outcome)
            val vm = ready(service)
            vm.requestSignOutEverywhere()
            assertEquals(SignOutStep.CONFIRMING_EVERYWHERE, vm.state.value.step)
            vm.confirm()
            assertEquals(SignOutStep.SIGNING_OUT_EVERYWHERE, vm.state.value.step)
            advanceUntilIdle()
            assertEquals(SignOutStep.NOT_SIGNED_IN, vm.state.value.step, "$outcome")
            assertEquals(1, service.everywheres)
            assertEquals(0, service.signOuts)
        }
    }

    @Test
    @DisplayName("signing out of all devices not confirmed: still signed in, and it says why")
    fun everywhereNotConfirmed() = runTest(dispatcher) {
        val cases = mapOf(
            IdentityError.Network to SignOutMessage.EVERYWHERE_OFFLINE,
            IdentityError.TemporarilyUnavailable to SignOutMessage.EVERYWHERE_NOT_CONFIRMED,
            IdentityError.InvalidDeviceProof to SignOutMessage.EVERYWHERE_NOT_CONFIRMED,
            IdentityError.UnexpectedResponse(500) to SignOutMessage.EVERYWHERE_NOT_CONFIRMED,
        )
        for ((error, message) in cases) {
            val vm = ready(FakeService(everywhereOutcome = RevokeAllOutcome.Failed(error)))
            vm.requestSignOutEverywhere()
            vm.confirm()
            advanceUntilIdle()
            assertEquals(SignOutStep.READY, vm.state.value.step, "$error")
            assertEquals(message, vm.state.value.message, "$error")
            // A new request clears the message; the phone can still sign out on its own.
            vm.requestSignOut()
            assertNull(vm.state.value.message)
            assertEquals(SignOutStep.CONFIRMING_SIGN_OUT, vm.state.value.step)
        }
    }

    @Test
    @DisplayName("an unexpected failure is reported and leaves the actions available")
    fun unexpected() = runTest(dispatcher) {
        val service = FakeService()
        val vm = ready(service)
        service.fails = true
        vm.requestSignOutEverywhere()
        vm.confirm()
        advanceUntilIdle()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        assertEquals(SignOutMessage.UNEXPECTED, vm.state.value.message)
        vm.requestSignOut()
        vm.confirm()
        advanceUntilIdle()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        assertEquals(SignOutMessage.UNEXPECTED, vm.state.value.message)
    }

    @Test
    @DisplayName("returning to Settings rechecks, but never interrupts a sign-out in progress")
    fun refresh() = runTest(dispatcher) {
        val service = FakeService(signedIn = false)
        val vm = ready(service)
        assertEquals(SignOutStep.NOT_SIGNED_IN, vm.state.value.step)
        service.signedIn = true
        vm.refresh()
        advanceUntilIdle()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        service.gate = CompletableDeferred()
        vm.requestSignOut()
        vm.confirm()
        advanceUntilIdle()
        vm.refresh()
        advanceUntilIdle()
        assertEquals(SignOutStep.SIGNING_OUT, vm.state.value.step)
        service.gate!!.complete(Unit)
        advanceUntilIdle()
        assertEquals(SignOutStep.NOT_SIGNED_IN, vm.state.value.step)
    }

    @Test
    @DisplayName("a cancellation from inside the service is a failure, not progress left showing")
    fun foreignCancellation() = runTest(dispatcher) {
        val vm = ready(FakeService().apply { cancels = true })
        vm.requestSignOutEverywhere()
        vm.confirm()
        advanceUntilIdle()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        assertEquals(SignOutMessage.UNEXPECTED, vm.state.value.message)
    }

    @Test
    @DisplayName("confirming with nothing to confirm does nothing")
    fun confirmWithoutRequest() = runTest(dispatcher) {
        val service = FakeService()
        val vm = ready(service)
        vm.confirm()
        advanceUntilIdle()
        assertEquals(SignOutStep.READY, vm.state.value.step)
        assertEquals(0, service.signOuts + service.everywheres)
    }
}
