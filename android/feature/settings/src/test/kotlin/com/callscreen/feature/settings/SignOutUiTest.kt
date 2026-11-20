package com.callscreen.feature.settings

import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasScrollToNodeAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollToNode
import com.callscreen.core.auth.RevokeAllOutcome
import com.callscreen.core.auth.SignOutOutcome
import com.callscreen.core.designsystem.theme.CallScreenTheme
import com.callscreen.core.network.identity.IdentityError
import com.callscreen.core.telephony.screening.ScreeningRoleStatus
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Settings' sign-out (A51), rendered with the real ViewModel over a fake service. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class SignOutUiTest {

    @get:Rule
    val compose = createComposeRule()

    private fun s(id: Int): String = RuntimeEnvironment.getApplication().getString(id)

    private class FakeService(
        var signedIn: Boolean = true,
        var everywhere: RevokeAllOutcome = RevokeAllOutcome.SignedOutEverywhere,
    ) : SignOutService {
        var signOuts = 0
        var everywheres = 0
        override suspend fun isSignedIn(): Boolean = signedIn
        override suspend fun signOut(): SignOutOutcome {
            signOuts++
            signedIn = false
            return SignOutOutcome.SignedOut(serverConfirmed = true)
        }
        override suspend fun signOutEverywhere(): RevokeAllOutcome {
            everywheres++
            return everywhere
        }
    }

    /** Settings with the account section composed: it is the last item of a lazy list. */
    private fun show(service: SignOutService) {
        compose.setContent {
            CallScreenTheme {
                TaskCenterRoute(signOutService = service)
            }
        }
        compose.waitForIdle()
        bring(s(AccountDeletionCopy.TITLE))
    }

    /** Scrolls Settings' list until [text] is composed. */
    private fun bring(text: String) {
        compose.onNode(hasScrollToNodeAction()).performScrollToNode(hasText(text))
        compose.waitForIdle()
    }

    /** Taps [text] in Settings' list. */
    private fun tap(text: String) {
        bring(text)
        compose.onNodeWithText(text).performClick()
        compose.waitForIdle()
    }

    /** Taps [text] in the dialog shown over Settings (not in the list). */
    private fun tapInDialog(text: String) {
        compose.onNode(hasText(text) and hasAnyAncestor(isDialog())).performClick()
        compose.waitForIdle()
    }

    private fun shown(text: String): Boolean = compose.onAllNodesWithText(text).fetchSemanticsNodes().isNotEmpty()

    @Test
    fun notSignedInShowsNoSignOutButStillOffersDeletion() {
        show(FakeService(signedIn = false))
        assertTrue(!shown(s(SignOutCopy.SIGN_OUT)))
        assertTrue(!shown(s(SignOutCopy.SIGN_OUT_EVERYWHERE)))
        assertTrue(shown(s(AccountDeletionCopy.TITLE)))
    }

    @Test
    fun aBuildWithoutSignInShowsNoSignOut() {
        show(SignOutService.None)
        assertTrue(!shown(s(SignOutCopy.SIGN_OUT)))
    }

    @Test
    fun signingOutAsksFirstThenSignsOutOnce() {
        val service = FakeService()
        show(service)
        tap(s(SignOutCopy.SIGN_OUT))
        assertTrue(shown(s(SignOutCopy.CONFIRM_TITLE)))
        assertTrue(shown(s(SignOutCopy.CONFIRM_MESSAGE)))
        assertEquals(0, service.signOuts)
        // The dialog's confirm button carries the same words as the entry button.
        tapInDialog(s(SignOutCopy.SIGN_OUT))
        assertEquals(1, service.signOuts)
        assertTrue("signed out: the actions go", !shown(s(SignOutCopy.SIGN_OUT_EVERYWHERE)))
    }

    @Test
    fun cancellingSendsNothing() {
        val service = FakeService()
        show(service)
        tap(s(SignOutCopy.SIGN_OUT_EVERYWHERE))
        assertTrue(shown(s(SignOutCopy.EVERYWHERE_CONFIRM_TITLE)))
        assertTrue(shown(s(SignOutCopy.EVERYWHERE_CONFIRM_MESSAGE)))
        tapInDialog(s(com.callscreen.core.ui.R.string.core_ui_cancel))
        assertTrue(!shown(s(SignOutCopy.EVERYWHERE_CONFIRM_TITLE)))
        assertEquals(0, service.everywheres + service.signOuts)
    }

    @Test
    fun anUnconfirmedSignOutEverywhereSaysThePhoneIsStillSignedIn() {
        val service = FakeService(everywhere = RevokeAllOutcome.Failed(IdentityError.Network))
        show(service)
        tap(s(SignOutCopy.SIGN_OUT_EVERYWHERE))
        tapInDialog(s(SignOutCopy.EVERYWHERE_CONFIRM))
        assertEquals(1, service.everywheres)
        assertTrue(shown(s(SignOutCopy.message(SignOutMessage.EVERYWHERE_OFFLINE))))
        // Still signed in: both actions remain, so the phone can sign out on its own.
        assertTrue(shown(s(SignOutCopy.SIGN_OUT)))
    }

    @Test
    fun aConfirmationShowsEvenWhenTheAccountSectionIsScrolledAway() {
        // The dialog is not inside the lazy list, so it shows without scrolling (review L2).
        compose.setContent {
            CallScreenTheme {
                TaskCenterScreen(
                    tasks = SetupTasks.of(ScreeningRoleStatus.NOT_HELD, contactsAccess = false),
                    signOut = SignOutState(step = SignOutStep.CONFIRMING_EVERYWHERE),
                )
            }
        }
        compose.onNode(hasText(s(SignOutCopy.EVERYWHERE_CONFIRM_TITLE)) and hasAnyAncestor(isDialog())).assertExists()
    }

    @Test
    fun deletionWaitsWhileASignOutRuns() {
        // On the deletion screen a sign-out's end would show no notice (review L1).
        compose.setContent {
            CallScreenTheme {
                TaskCenterScreen(
                    tasks = SetupTasks.of(ScreeningRoleStatus.NOT_HELD, contactsAccess = false),
                    signOut = SignOutState(step = SignOutStep.SIGNING_OUT),
                )
            }
        }
        bring(s(AccountDeletionCopy.TITLE))
        compose.onNodeWithText(s(AccountDeletionCopy.TITLE)).assertIsNotEnabled()
    }

    @Test
    fun whileSigningOutTheButtonsWaitAndProgressShows() {
        compose.setContent {
            CallScreenTheme {
                TaskCenterScreen(
                    tasks = SetupTasks.of(ScreeningRoleStatus.NOT_HELD, contactsAccess = false),
                    signOut = SignOutState(step = SignOutStep.SIGNING_OUT_EVERYWHERE),
                )
            }
        }
        bring(s(SignOutCopy.EVERYWHERE_PROGRESS))
        compose.onNodeWithText(s(SignOutCopy.SIGN_OUT)).assertIsNotEnabled()
        compose.onNodeWithText(s(SignOutCopy.SIGN_OUT_EVERYWHERE)).assertIsNotEnabled()
    }
}
