package com.callscreen.feature.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import com.callscreen.core.designsystem.theme.CallScreenTheme
import com.callscreen.core.ui.components.AegisDialog

/** What the account section's sign-out buttons and dialogs do. */
public class SignOutActions(
    public val onSignOut: () -> Unit = {},
    public val onSignOutEverywhere: () -> Unit = {},
    public val onConfirm: () -> Unit = {},
    public val onCancel: () -> Unit = {},
)

/** The strings sign-out shows, by name, for the copy and layout tests. */
internal object SignOutCopy {
    val SIGN_OUT = R.string.settings_signout_button
    val SIGN_OUT_EVERYWHERE = R.string.settings_signout_everywhere_button
    val CONFIRM_TITLE = R.string.settings_signout_confirm_title
    val CONFIRM_MESSAGE = R.string.settings_signout_confirm_message
    val EVERYWHERE_CONFIRM_TITLE = R.string.settings_signout_everywhere_confirm_title
    val EVERYWHERE_CONFIRM_MESSAGE = R.string.settings_signout_everywhere_confirm_message
    val EVERYWHERE_CONFIRM = R.string.settings_signout_everywhere_confirm
    val PROGRESS = R.string.settings_signout_progress
    val EVERYWHERE_PROGRESS = R.string.settings_signout_everywhere_progress

    fun message(message: SignOutMessage): Int = when (message) {
        SignOutMessage.EVERYWHERE_OFFLINE -> R.string.settings_signout_message_everywhere_offline
        SignOutMessage.EVERYWHERE_NOT_CONFIRMED -> R.string.settings_signout_message_everywhere_not_confirmed
        SignOutMessage.UNEXPECTED -> R.string.settings_signout_message_unexpected
    }
}

/**
 * Sign out and sign out of all devices (A51), shown only while this phone is
 * signed in. No Google account name or email is shown (ADR-0035: the app
 * neither stores nor displays them).
 */
@Composable
internal fun SignOutSection(state: SignOutState, actions: SignOutActions) {
    if (state.step == SignOutStep.CHECKING || state.step == SignOutStep.NOT_SIGNED_IN) return
    val busy = state.busy
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        OutlinedButton(onClick = actions.onSignOut, enabled = !busy, modifier = Modifier.fillMaxWidth()) {
            Text(text = stringResource(SignOutCopy.SIGN_OUT), color = CallScreenTheme.colors.content.primary)
        }
        OutlinedButton(onClick = actions.onSignOutEverywhere, enabled = !busy, modifier = Modifier.fillMaxWidth()) {
            Text(text = stringResource(SignOutCopy.SIGN_OUT_EVERYWHERE), color = CallScreenTheme.colors.content.primary)
        }
        when (state.step) {
            SignOutStep.SIGNING_OUT -> Progress(SignOutCopy.PROGRESS)
            SignOutStep.SIGNING_OUT_EVERYWHERE -> Progress(SignOutCopy.EVERYWHERE_PROGRESS)
            else -> Unit
        }
        state.message?.let { message ->
            Text(
                text = stringResource(SignOutCopy.message(message)),
                style = CallScreenTheme.typography.bodyMedium,
                color = CallScreenTheme.colors.status.warning.text,
                modifier = Modifier.semantics { liveRegion = LiveRegionMode.Assertive },
            )
        }
    }
}

/** True while a sign-out runs: the account section's other actions wait (A4 review L1). */
internal val SignOutState.busy: Boolean
    get() = step == SignOutStep.SIGNING_OUT || step == SignOutStep.SIGNING_OUT_EVERYWHERE

/**
 * The confirmations, shown over the whole Settings screen rather than inside
 * its scrolling list: a list item off screen is not composed, and its dialog
 * would not show (A4 review L2).
 */
@Composable
internal fun SignOutDialogs(state: SignOutState, actions: SignOutActions) {
    when (state.step) {
        SignOutStep.CONFIRMING_SIGN_OUT -> AegisDialog(
            title = stringResource(SignOutCopy.CONFIRM_TITLE),
            message = stringResource(SignOutCopy.CONFIRM_MESSAGE),
            confirmText = stringResource(SignOutCopy.SIGN_OUT),
            onConfirm = actions.onConfirm,
            onDismiss = actions.onCancel,
        )
        SignOutStep.CONFIRMING_EVERYWHERE -> AegisDialog(
            title = stringResource(SignOutCopy.EVERYWHERE_CONFIRM_TITLE),
            message = stringResource(SignOutCopy.EVERYWHERE_CONFIRM_MESSAGE),
            confirmText = stringResource(SignOutCopy.EVERYWHERE_CONFIRM),
            onConfirm = actions.onConfirm,
            onDismiss = actions.onCancel,
        )
        else -> Unit
    }
}

@Composable
private fun Progress(text: Int) {
    Text(
        text = stringResource(text),
        style = CallScreenTheme.typography.bodyMedium,
        color = CallScreenTheme.colors.content.secondary,
        modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
    )
}
