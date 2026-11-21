package com.callscreen.feature.onboarding

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

/**
 * The "Continue with Google" button, drawn to Google's Sign in with Google
 * branding guidelines (https://developers.google.com/identity/branding-guidelines,
 * read 2026-11-20; see docs/ux/android/GOOGLE-SIGN-IN-BRANDING.md):
 *
 * - The light theme: fill #FFFFFF, a 1 dp inside stroke #747775, text #1F1F1F.
 *   It is used on every app theme (Google allows the light button on any
 *   background).
 * - The standard "G" logo, unchanged: Google's own rendering, cut unscaled out
 *   of the light, square, no-text button in Google's official asset pack
 *   (signin-assets.zip), one PNG per density (res/drawable-*dpi/
 *   ic_google_g_logo.png; hdpi, which the pack lacks, is the 4x one scaled
 *   down), shown at 20 dp on the white fill it was drawn on.
 * - Android padding: 12 dp before the logo, 10 dp between logo and text,
 *   12 dp after the text; a 40 dp minimum height (48 dp touch target); the
 *   pill shape.
 * - Medium weight, 14/20 sp. Google Sans is not bundled with the app; the
 *   system sans-serif (Roboto on Android) is used: see the branding note.
 * - Disabled: the guidelines' disabled colours (fill #FFFFFF at 38%, stroke
 *   #1F1F1F at 12%, text and logo at 38%).
 *
 * [text] is the approved "Continue with Google" in the app's language.
 */
@Composable
internal fun GoogleSignInButton(
    text: String,
    onClick: () -> Unit,
    enabled: Boolean,
    modifier: Modifier = Modifier,
) {
    val shape = RoundedCornerShape(20.dp)
    Box(
        contentAlignment = Alignment.Center,
        modifier = modifier
            .fillMaxWidth()
            .heightIn(min = 48.dp)
            .clip(shape)
            .clickable(enabled = enabled, role = Role.Button, onClick = onClick),
    ) {
        Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.Center,
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 40.dp)
                .background(if (enabled) Fill else FillDisabled, shape)
                .border(1.dp, if (enabled) Stroke else StrokeDisabled, shape)
                .padding(start = 12.dp, end = 12.dp),
        ) {
            // The text names the action; the logo is Google's mark, not a label.
            Image(
                painter = painterResource(R.drawable.ic_google_g_logo),
                contentDescription = null,
                modifier = Modifier.size(20.dp).alpha(if (enabled) 1f else DISABLED_ALPHA),
            )
            Spacer(Modifier.width(10.dp))
            Text(
                text = text,
                style = TextStyle(
                    fontFamily = FontFamily.Default,
                    fontWeight = FontWeight.Medium,
                    fontSize = 14.sp,
                    lineHeight = 20.sp,
                    color = if (enabled) TextColor else TextDisabled,
                    textAlign = TextAlign.Center,
                ),
                modifier = Modifier.padding(vertical = 10.dp),
            )
        }
    }
}

private const val DISABLED_ALPHA = 0.38f
private val Fill = Color(0xFFFFFFFF)
private val Stroke = Color(0xFF747775)
private val TextColor = Color(0xFF1F1F1F)
private val FillDisabled = Color(0x61FFFFFF)
private val StrokeDisabled = Color(0x1F1F1F1F)
private val TextDisabled = Color(0x611F1F1F)
