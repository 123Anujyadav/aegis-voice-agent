# Physical-device test checklist: Google sign-in and sign-out (S1–S10)

- **As of:** 2026-11-20, Android A4 (`feat/a4-android-auth-ui` at `867f828`, stacked on A2 and A3; **not pushed or merged**).
- **Purpose:** the cases that show, on real phones, that Google sign-in (ADR-0035, ADR-0036) and sign-out (OD-14 option B) work end to end. The plan's **proposed** M1 acceptance criteria for this work (not separately approved by the owner) need S1–S9 **Passed**, with redacted evidence ([`ANDROID-IDENTITY-DECISIONS-2026-11-14.md`](ANDROID-IDENTITY-DECISIONS-2026-11-14.md) §3).
- **Every result row stays "Not run" until someone runs it on a real phone and records the evidence** in a session record. Use [`DEVICE-TEST-EVIDENCE-TEMPLATE.md`](DEVICE-TEST-EVIDENCE-TEMPLATE.md), **adapted**: replace its case rows with S1–S10, and use §3 below for redaction and clean-up. Emulator runs and unit tests never count.
- **Named S1–S10** so they never collide with the carrier cases M1–M12 ([`PHYSICAL-DEVICE-TEST-CHECKLIST.md`](PHYSICAL-DEVICE-TEST-CHECKLIST.md)).
- **Who runs it:** the owner, or testers the owner names, on their own phones and their own Google accounts. Claude Code prepared it and can analyse the recorded evidence.

## 1. What must exist first (none of it does yet)

Each item needs the owner's separate approval, in the approved order (Android identity plan Q7; `AUTH-DECISIONS-2026-11-13.md` decision 8):

1. **D2:** the permanent package name (Google's Android OAuth clients are tied to it).
2. **A Google Cloud project** with the OAuth consent screen in testing mode (the testers' emails), a **web** client and **Android** clients for each package and signing certificate (SHA-1). No client secret is used.
3. **The domain (B3) and staging (R2, X5):** identity and edge-api deployed with migrations up to `0012`, TLS with two pins per host; identity's five Google settings, all or none: `CS_IDENTITY_GOOGLE_SERVER_CLIENT_ID`, `CS_IDENTITY_GOOGLE_ANDROID_CLIENT_IDS`, `CS_IDENTITY_GOOGLE_SUBJECT_KEYRING_FILE` (a Secret file), `CS_IDENTITY_GOOGLE_ALLOWED_EMAILS_FILE` (the tester allowlist) and `CS_IDENTITY_ACCOUNT_CREATION_HOURLY_CAP` (5); and identity's egress to `www.googleapis.com`.
4. **A build** with `callscreen.identityBaseUrl`, `callscreen.edgeApiBaseUrl`, both pin sets and `callscreen.googleServerClientId` (the release preflight refuses a release without them), signed with a key that has an Android OAuth client.

A build without item 4 says "Sign-in is not available in this build." and asks Google nothing; that is the only behaviour testable today. A build with item 4 but without items 2–3 does open Google's sheet, and then fails.

## 2. Phones and accounts

- **Two phones (A and B)** for S6 and S7, ideally one on Android 13 or earlier (Credential Manager through Google Play services) and one on Android 14 or later (the system Credential Manager).
- **Google accounts:** at least two **on the allowlist** (one per phone; S7 uses the same account on both) and one **not** on it (S4).
- Google Play services up to date on both phones.
- **Server evidence** comes from staging's identity audit log, read by whoever operates staging. Google sign-in's audit events carry **no account identifier** (`app/google_signin.go`): a new account shows as `identity.account.created`; every sign-in as `identity.google.signed_in` (with its session); sign-out as `identity.session.logged_out`; sign-out of all devices as `identity.session.revoked_all` for the calling session.

## 3. Evidence and privacy

In addition to the template's rules:
- **Never record an ID token, a refresh token or an access token**, not even partly. A release build logs none (the app logs nothing); none should be captured from anywhere else.
- **Redact Google account names, email addresses and profile photos** shown on Google's sheet: an email to its first letter and domain ("t•••@gmail.com"), a name to its initial, a photo blurred. The app itself shows none of them (ADR-0035).
- **Keep the allowlist file out of the evidence.** Refer to testers by role ("tester 1").
- Staging log excerpts are redacted the same way.

## 4. The cases

| # | Case | Steps | Expected |
|---|---|---|---|
| S1 | **Sign-up by an allowlisted tester** | Fresh install. Welcome → Get Protected → SIM → Continue → **Continue with Google** → choose an allowlisted account | The Google sheet opens over the app; after choosing, onboarding continues (screening-role rationale or assistant setup). Staging: `identity.account.created`, then `identity.google.signed_in` |
| S2 | **Sign in again after signing out** | After S5 on the same phone: from A73 → **Sign in** (or Welcome, if the app was restarted) → Get Protected → SIM → Continue → **Continue with Google** → the same account | Google's account chooser is shown (it always is for this button), and the phone signs in again. Staging: `identity.google.signed_in` **without** a new `identity.account.created` (the same account) |
| S3 | **Restart and refresh** | Signed in and past the splash: force-stop and reopen. Then leave the app signed in for **more than one hour** (the session check runs at most hourly, and only when the app comes to the foreground) and bring it to the foreground | After the restart: opens signed in (no onboarding). After the hour: still signed in, no A73. Staging: a successful refresh for that session (`POST /v1/token/refresh` 200) at that time |
| S4 | **A non-allowlisted account is refused** | Continue with Google → choose the non-allowlisted account | "This Google account cannot sign in yet." The phone stays on the sign-in step; nothing is stored. Staging: no `identity.account.created` |
| S5 | **Sign out ends the server session** | Signed in: Settings → **Sign out** → confirm | "Sign out?" dialog first. Then A73 with "You signed out." Staging: `identity.session.logged_out` for that session |
| S6 | **Sign out of all devices from phone A signs out phone B** | Same account signed in on A and B. On A: Settings → **Sign out of all devices** → **Sign out everywhere** | A: A73 "You signed out of all devices." Staging: `identity.session.revoked_all` for A's session. B: its access token stops working within about 15 minutes (plus 60 s clock skew; O17); B shows A73 (the title, with no reason line) at its **first session check after that**: up to about an hour after B's previous check, when B's app is in the foreground |
| S7 | **A second phone reaches the same account** | Sign in on B with the account used on A | Both phones signed in. Staging: B's `identity.google.signed_in` **without** a new `identity.account.created` |
| S8 | **Account deletion, then a new account** | Settings → Delete account → confirm; then sign in again with the same Google account | The deletion screen reports the deletion. Signing in again creates a **new** account (the old id is tombstoned, INV-ID-7 option A). Staging: the erasure, then a new `identity.account.created` |
| S9 | **Sign-out while offline** | Signed in: airplane mode → Settings → Sign out → confirm | Within about 20 seconds: A73 "You signed out." (this phone always signs out, Android identity plan Q2). Staging: **no** `identity.session.logged_out`; the server session ends at its own expiry. Then sign in again, go offline, and try Sign out of all devices: the screen says it could not confirm the other devices were signed out and that this phone is still signed in |
| S10 | **Cancelling the Google sheet** | Continue with Google → close the sheet (Back or tap outside) | Back on the sign-in step, no message, nothing stored; Continue with Google works again |

## 5. Results (filled in by the tester)

| # | Phones (maker, model, Android) | Date | Result | Evidence (redacted) | Notes |
|---|---|---|---|---|---|
| S1 | | | **Not run** | | |
| S2 | | | **Not run** | | |
| S3 | | | **Not run** | | |
| S4 | | | **Not run** | | |
| S5 | | | **Not run** | | |
| S6 | | | **Not run** | | |
| S7 | | | **Not run** | | |
| S8 | | | **Not run** | | |
| S9 | | | **Not run** | | |
| S10 | | | **Not run** | | |

A mismatch between observed and expected is a finding: record it exactly, with its evidence, and do not mark the case Passed.
