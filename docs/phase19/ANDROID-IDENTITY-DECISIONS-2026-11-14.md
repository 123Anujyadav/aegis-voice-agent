# Android identity plan (A1–A5): the owner's decisions

- **Purpose:** the record of the owner's decisions for the M1 Android identity work (A1–A5: Google sign-in, sign-out and sign-out of all devices on Android, under ADR-0035 and ADR-0036), which code comments, commits and documents cite as **"owner decision Q1"** … **"Q7"** and **"A2 decision 1"** … **"4"**. They were given in the owner's working session with Claude Code and are recorded here, by Claude Code, on 2026-11-20, so that every citation resolves to something in the repository.
- **Not to be confused with** ADR-0033's Q2–Q7 or the translation decisions Q1–Q8 (`OWNER-DECISION-PACKET-2026-11-05.md`): those are different decision sets. Where ambiguity matters, cite these as **"Android identity plan Q1"** (or "A-plan Q1").
- **Status of the work they govern (2026-11-20):** A1 merged (#323, `0122752`); A2–A5 committed on local branches only, **not pushed, not merged, and not yet reviewed under OD-12**.

## 1. The plan's decisions (owner, 2026-11-14)

The plan proposed each; the owner approved all seven as proposed.

| # | Decision | Where it shows |
|---|---|---|
| **Q1** | **Onboarding:** the phone-number step is removed from the M1 onboarding path; its code is kept (ADR-0035: SMS sign-in is not offered while it is in force) | A4: onboarding goes Welcome → SIM → "Continue with Google"; no route leads to the phone-number screen |
| **Q2** | **Offline sign-out:** sign-out (logout) **always** signs this phone out, with a bounded server retry; sign-out of all devices (revoke-all) reports success **only** when the server confirms it | A2 (`IdentityAuthenticator.signOut` / `signOutEverywhere`), A4 (Settings copy) |
| **Q3** | **Device key on sign-out:** kept. It is destroyed only after a confirmed account deletion, as before | A2 |
| **Q4** | **Google sign-in in CI:** no backend test hook for a fake Google key server; MockWebServer on Android plus the backend's own tests | A1, A2 tests |
| **Q5** | **Play Integrity at M1:** left unset; sessions are recorded as unverified | No change made |
| **Q6** | **Which builds get Google sign-in:** the internal-track release, and staging with a shared staging signing key; debug builds optional | Build value `GOOGLE_SERVER_CLIENT_ID` (A3) |
| **Q7** | **External setup order:** the package name (D2) → the Google Cloud project and OAuth clients → the domain (B3) and staging (R2), including identity's egress to Google → Play (X1, X2, R3). Each item approved separately, as in `AUTH-DECISIONS-2026-11-13.md` decision 8 | `GOOGLE-SIGNIN-DEVICE-TEST-CHECKLIST.md` §1 |

## 2. A2's decisions (owner, 2026-11-20)

| # | Decision |
|---|---|
| **1** | Sign-out retry policy: at most 3 attempts, 1 s then 2 s apart, within about 20 s in all |
| **2** | A new end-of-session cause `SIGNED_OUT_EVERYWHERE`, reusing the existing "You signed out." text until A4 (A4 gave it "You signed out of all devices.") |
| **3** | Google sign-in with a session already stored returns `AlreadySignedIn` and never replaces it |
| **4** | The live contract tests use the development server's test-only OTP fixture for logout and revoke-all; no Google credentials |

**Remediation M1 (owner, 2026-11-20):** every sign-out attempt is bounded to the time left in the 20-second budget (A2 commits `ac94bf8`, `491aea6`).

## 3. M1's acceptance criteria for this work

From the plan (§11), built on OD-10's exit evidence and the owner's decision 6 of 2026-11-13:

- a release run of `release-android.yml` from the protected Environment, and the `.aab` on Play's internal track;
- **at least one** allowlisted tester (target 3–4) signs up and signs in with Google on a physical phone against staging;
- the session survives a restart and refreshes past 15 minutes;
- sign-out and sign-out of all devices both work on physical phones: **S1–S9 Passed**, with redacted evidence ([`GOOGLE-SIGNIN-DEVICE-TEST-CHECKLIST.md`](GOOGLE-SIGNIN-DEVICE-TEST-CHECKLIST.md));
- a non-allowlisted account is refused with the generic message;
- the tester turns blocking on (T3 started);
- all CI green; no secrets in the repository.

**None of these is met today.**

## 4. How this work proceeds (owner, 2026-11-20)

The owner authorised Claude Code to plan, build, test, review and commit the roadmap **locally** without routine approval. It does **not** authorise pushing, pull requests, merging, deployment, publishing, or any external service, account or credential: each of those needs the owner's specific approval. Identity changes also need the independent human review (OD-12) before merge.
