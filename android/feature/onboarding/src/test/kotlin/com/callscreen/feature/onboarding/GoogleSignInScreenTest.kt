package com.callscreen.feature.onboarding

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import com.callscreen.core.designsystem.theme.CallScreenTheme
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/** The "Continue with Google" screen (A02g): its words, its button, and twice the font. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
// Real text measurement for the large-font case.
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class GoogleSignInScreenTest {

    @get:Rule
    val compose = createComposeRule()

    private fun s(id: Int): String = RuntimeEnvironment.getApplication().getString(id)


    @Test
    fun theScreenOffersContinueWithGoogle() {
        var taps = 0
        compose.setContent { CallScreenTheme { GoogleSignInScreen(state = GoogleSignInState(), onContinue = { taps++ }) } }
        compose.onNodeWithText(s(R.string.onboarding_google_title)).assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_continue)).assertIsEnabled().performClick()
        assertEquals(1, taps)
    }

    @Test
    fun whileSigningInTheWordsAreShownBesideTheSpinner() {
        compose.setContent { CallScreenTheme { GoogleSignInScreen(state = GoogleSignInState(step = GoogleSignInStep.SIGNING_IN), onContinue = {}) } }
        compose.onNodeWithText(s(R.string.onboarding_google_progress)).assertIsDisplayed()
    }

    @Test
    fun whileSigningInTheGoogleButtonCannotBeTappedAgain() {
        compose.setContent { CallScreenTheme { GoogleSignInScreen(state = GoogleSignInState(step = GoogleSignInStep.SIGNING_IN), onContinue = {}) } }
        compose.onNodeWithText(s(R.string.onboarding_google_continue)).assertIsNotEnabled()
    }

    // Owner decision of 2026-11-20: an existing session is never replaced; its
    // state is said and an explicit sign-out offered.
    @Test
    fun aSessionAlreadyOnThePhoneIsSaidWithContinueAndSignOut() {
        var continued = 0
        var signedOut = 0
        compose.setContent {
            CallScreenTheme {
                GoogleSignInScreen(
                    state = GoogleSignInState(step = GoogleSignInStep.ALREADY_SIGNED_IN),
                    onContinue = { error("Google must not be asked while a session is on the phone") },
                    onContinueWithExisting = { continued++ },
                    onSignOutExisting = { signedOut++ },
                )
            }
        }
        compose.onNodeWithText(s(R.string.onboarding_google_already_signed_in)).assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_already_signed_in_detail)).assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_continue)).assertDoesNotExist()
        compose.onNodeWithText(s(R.string.onboarding_google_already_continue)).performScrollTo().performClick()
        compose.onNodeWithText(s(R.string.onboarding_google_already_sign_out)).performScrollTo().performClick()
        assertEquals(1, continued)
        assertEquals(1, signedOut)
    }

    @Test
    fun whileSigningOutTheChoicesAreDisabledAndTheWordsSaid() {
        compose.setContent {
            CallScreenTheme { GoogleSignInScreen(state = GoogleSignInState(step = GoogleSignInStep.SIGNING_OUT), onContinue = {}) }
        }
        compose.onNodeWithText(s(R.string.onboarding_google_signing_out)).assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_already_continue)).assertIsNotEnabled()
        compose.onNodeWithText(s(R.string.onboarding_google_already_sign_out)).assertIsNotEnabled()
    }

    @Test
    fun aBuildWithoutGoogleSignInSaysSoAndCannotStartIt() {
        compose.setContent {
            CallScreenTheme { GoogleSignInScreen(state = GoogleSignInState(message = GoogleSignInMessage.NOT_CONFIGURED), onContinue = {}) }
        }
        compose.onNodeWithText(s(R.string.onboarding_google_message_not_configured)).assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_continue)).assertIsNotEnabled()
    }

    @Test
    fun everyMessageHasWordsAndNoArgument() {
        for (message in GoogleSignInMessage.entries) {
            val text = s(googleMessageText(message))
            assertTrue("$message", text.isNotBlank() && !text.contains("%"))
        }
    }

    @Test
    fun atTwiceTheFontTheMessageAndTheButtonStayReachable() {
        compose.setContent {
            val density = LocalDensity.current
            CompositionLocalProvider(LocalDensity provides Density(density.density, fontScale = 2f)) {
                CallScreenTheme {
                    Box(Modifier.size(width = 320.dp, height = 480.dp)) {
                        GoogleSignInScreen(state = GoogleSignInState(message = GoogleSignInMessage.GOOGLE_UNAVAILABLE), onContinue = {})
                    }
                }
            }
        }
        compose.onNodeWithText(s(R.string.onboarding_google_message_google_unavailable)).performScrollTo().assertIsDisplayed()
        compose.onNodeWithText(s(R.string.onboarding_google_continue)).performScrollTo().assertIsDisplayed()
    }
}
