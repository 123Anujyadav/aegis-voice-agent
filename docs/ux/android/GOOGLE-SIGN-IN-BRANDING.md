# Sign in with Google: branding (A02g)

**Status:** built locally, 2026-11-21, on the owner's decision of 2026-11-20 ("use official Google branding after checking the applicable guidelines and document the source"). Not merged; part of the OD-12 review package.

## Sources (read 2026-11-20)

| Source | What was taken from it |
|---|---|
| Google, *Sign in with Google branding guidelines*: https://developers.google.com/identity/branding-guidelines | A custom button is allowed if it follows the guidelines. The standard colour "G" on a white background, unmodified. Light theme: fill `#FFFFFF`, 1 px inside stroke `#747775`, text `#1F1F1F`. Font Google Sans Medium 14/20. Android padding: 12 dp left, 10 dp between logo and text, 12 dp right. Approved texts include "Continue with Google"; localised versions are encouraged. Disabled state colours. |
| Android Developers, *Authenticate users with Sign in with Google*: https://developer.android.com/identity/sign-in/credential-manager-siwg | Credential Manager flow (already built in A3). |
| Google's official asset pack: https://developers.google.com/static/identity/images/signin-assets.zip | The "G" artwork. |

## What was built

- **Component:** `android/feature/onboarding/src/main/kotlin/com/callscreen/feature/onboarding/GoogleSignInButton.kt`, used by `GoogleSignInScreen`.
- **Logo:** `res/drawable-{mdpi,xhdpi,xxhdpi,xxxhdpi}/ic_google_g_logo.png`.
  - The 2026 asset pack draws the "G" with a gradient and a blur filter, which an Android vector drawable cannot reproduce faithfully. So the logo is Google's own raster rendering.
  - It is the centre 20 dp square (10–30 dp) of the pack's *Light, no text, square, Android+Web* button PNG at 1x, 2x, 3x and 4x. It was cut **unscaled and unrecoloured**, so the pixels are exactly Google's, on the white fill they were drawn on.
  - The pack has no 1.5x rendering, so the hdpi image (30 px) is the 4x rendering scaled down (Lanczos). Proportions and colours are unchanged.
- **Theme:** the light button on every app theme.
- **Shape and size:** pill shape, 40 dp minimum visual height, 48 dp touch target, full width with the logo and text centred together.
- **Text:** the approved "Continue with Google" (`onboarding_google_continue`). It will be localised by the translators, keeping "Google" as written.

## Choices that need the owner's or a designer's confirmation

1. **Font:** Google Sans is not bundled; the system sans-serif (Roboto on Android) at Medium 14/20 sp is used. Bundling Google Sans needs its licence checked.
2. **The asset pack has no licence file.** Use of Google's marks is governed by the branding guidelines and Google's brand terms. Confirm before release.
3. **Full-width button and pill shape:** both are permitted shapes and sizes in our reading. A design review should confirm.

## Not done

- No dark-theme button variant.
- No "signed in as" line.
- No other Google marks.
