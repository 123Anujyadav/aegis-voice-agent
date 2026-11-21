package com.callscreen.feature.onboarding

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.AccountCircle
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import androidx.hilt.navigation.compose.hiltViewModel
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.callscreen.core.designsystem.theme.CallScreenTheme
import com.callscreen.core.ui.components.AegisPrimaryButton
import com.callscreen.core.ui.components.AegisScreenColumn

/**
 * The "Continue with Google" step (ADR-0035), wired to the identity flow.
 * [onSignedIn] runs once, after the session is stored.
 */
@Composable
public fun GoogleSignInRoute(
    onSignedIn: () -> Unit,
    modifier: Modifier = Modifier,
    viewModel: GoogleSignInViewModel = hiltViewModel(),
) {
    val state by viewModel.state.collectAsStateWithLifecycle()
    val context = LocalContext.current
    LaunchedEffect(state.step, state.signedInHandled) {
        if (state.step == GoogleSignInStep.SIGNED_IN && !state.signedInHandled) {
            viewModel.onSignedInHandled()
            onSignedIn()
        }
    }
    GoogleSignInScreen(
        state = state,
        // Credential Manager shows its sheet over the Activity; it is looked
        // up at the tap and handed to that one sign-in, never kept.
        onContinue = { context.findActivity()?.let(viewModel::signIn) },
        onContinueWithExisting = viewModel::continueWithExistingSession,
        onSignOutExisting = viewModel::signOutExistingSession,
        modifier = modifier,
    )
}

/** The stateless screen. */
@Composable
public fun GoogleSignInScreen(
    state: GoogleSignInState,
    onContinue: () -> Unit,
    modifier: Modifier = Modifier,
    onContinueWithExisting: () -> Unit = {},
    onSignOutExisting: () -> Unit = {},
) {
    val existing = state.step == GoogleSignInStep.ALREADY_SIGNED_IN || state.step == GoogleSignInStep.SIGNING_OUT
    AegisScreenColumn(modifier = modifier) {
        Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(16.dp),
            modifier = Modifier.padding(top = 32.dp),
        ) {
            Icon(
                imageVector = Icons.Default.AccountCircle,
                contentDescription = null, // decorative: the title says what this is
                tint = CallScreenTheme.colors.action.primary.fill,
                modifier = Modifier.size(72.dp),
            )
            Text(
                text = stringResource(R.string.onboarding_google_title),
                style = CallScreenTheme.typography.headlineMedium,
                fontWeight = FontWeight.Bold,
                color = CallScreenTheme.colors.content.primary,
            )
            Text(
                text = stringResource(R.string.onboarding_google_subtitle),
                style = CallScreenTheme.typography.bodyLarge,
                color = CallScreenTheme.colors.content.secondary,
            )
            if (existing) {
                Text(
                    text = stringResource(R.string.onboarding_google_already_signed_in),
                    style = CallScreenTheme.typography.bodyLarge,
                    fontWeight = FontWeight.Bold,
                    color = CallScreenTheme.colors.content.primary,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
                Text(
                    text = stringResource(R.string.onboarding_google_already_signed_in_detail),
                    style = CallScreenTheme.typography.bodyMedium,
                    color = CallScreenTheme.colors.content.secondary,
                )
            }
            if (state.step == GoogleSignInStep.SIGNING_OUT) {
                Text(
                    text = stringResource(R.string.onboarding_google_signing_out),
                    style = CallScreenTheme.typography.bodyMedium,
                    color = CallScreenTheme.colors.content.secondary,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
            }
            // The words are said here while a sign-in is in flight (the button is disabled).
            if (state.step == GoogleSignInStep.SIGNING_IN) {
                Text(
                    text = stringResource(R.string.onboarding_google_progress),
                    style = CallScreenTheme.typography.bodyMedium,
                    color = CallScreenTheme.colors.content.secondary,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
            }
            state.message?.let { message ->
                Text(
                    text = stringResource(googleMessageText(message)),
                    style = CallScreenTheme.typography.bodyMedium,
                    color = CallScreenTheme.colors.status.warning.text,
                    modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                )
            }
        }

        if (existing) {
            Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.padding(bottom = 16.dp)) {
                AegisPrimaryButton(
                    text = stringResource(R.string.onboarding_google_already_continue),
                    onClick = onContinueWithExisting,
                    enabled = state.step == GoogleSignInStep.ALREADY_SIGNED_IN,
                )
                TextButton(onClick = onSignOutExisting, enabled = state.step == GoogleSignInStep.ALREADY_SIGNED_IN) {
                    Text(
                        text = stringResource(R.string.onboarding_google_already_sign_out),
                        color = CallScreenTheme.colors.action.primary.fill,
                    )
                }
            }
        } else {
            GoogleSignInButton(
                text = stringResource(R.string.onboarding_google_continue),
                onClick = onContinue,
                enabled = state.message != GoogleSignInMessage.NOT_CONFIGURED && state.step == GoogleSignInStep.READY,
                modifier = Modifier.padding(bottom = 16.dp),
            )
        }
    }
}

/** The text for a message: a string resource with no argument, so it can never carry a token or server text. */
internal fun googleMessageText(message: GoogleSignInMessage): Int = when (message) {
    GoogleSignInMessage.NOT_CONFIGURED -> R.string.onboarding_google_message_not_configured
    GoogleSignInMessage.NO_GOOGLE_ACCOUNT -> R.string.onboarding_google_message_no_account
    GoogleSignInMessage.GOOGLE_UNAVAILABLE -> R.string.onboarding_google_message_google_unavailable
    GoogleSignInMessage.REFUSED -> R.string.onboarding_google_message_refused
    GoogleSignInMessage.OFFLINE -> R.string.onboarding_google_message_offline
    GoogleSignInMessage.SERVICE_UNAVAILABLE -> R.string.onboarding_google_message_service_unavailable
    GoogleSignInMessage.COULD_NOT_SAVE -> R.string.onboarding_google_message_could_not_save
    GoogleSignInMessage.UNEXPECTED -> R.string.onboarding_google_message_unexpected
}

/** The Activity behind a Compose context (it may be wrapped, for example by a theme). */
internal tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}

@Preview
@Composable
private fun GoogleSignInScreenPreview() {
    CallScreenTheme {
        GoogleSignInScreen(state = GoogleSignInState(), onContinue = {})
    }
}
