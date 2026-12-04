# Android identity plan (A1–A5): the owner's decisions

- **Purpose:** the record of the owner's decisions for the M1 Android identity work (A1–A5: Google sign-in, sign-out and sign-out of all devices on Android, under ADR-0035 and ADR-0036), which code comments, commits and documents cite as **"owner decision Q1"** … **"Q7"** and **"A2 decision 1"** … **"4"**. They were given in the owner's working session with Claude Code and are recorded here, by Claude Code, on 2026-11-20, so that every citation resolves to something in the repository.
- **Not to be confused with** ADR-0033's Q2–Q7 or the translation decisions Q1–Q8 (`OWNER-DECISION-PACKET-2026-11-05.md`): those are different decision sets. Where ambiguity matters, cite these as **"Android identity plan Q1"** (or "A-plan Q1").
- **Status of the work they govern (2026-11-20):** A1 merged (#323, `0122752`); A2–A5 committed on local branches only, **not pushed, not merged, and not yet reviewed under OD-12**.

## 1. The plan's decisions (owner, 2026-11-14)

The plan (Claude Code, 2026-11-14) proposed each decision. The owner's A1 authorization of 2026-11-14 (14:31 UTC) states: **"The owner has approved all seven M1 decisions (Q1–Q7)"**, and restates each one, quoted in the second column. Where the plan's proposal said more than the owner's restatement, the extra is marked *(plan)*.

| # | Decision as proposed in the plan | The owner's restatement (2026-11-14) | Where it shows |
|---|---|---|---|
| **Q1** | The phone-number step is removed from the M1 onboarding path; its code is kept (ADR-0035: SMS sign-in is not offered while it is in force) | "Remove phone-number onboarding step in the future A4 UI task, preserving existing code." | A4: onboarding goes Welcome → SIM → "Continue with Google"; no route leads to the phone-number screen (a debug-only start option can still open it) |
| **Q2** | Sign-out (logout) **always** signs this phone out, with a bounded server retry; sign-out of all devices (revoke-all) reports success **only** when the server confirms it | "Local logout behavior and server-confirmed revoke-all behavior are for the future authenticator/UI integration." | A2 (`IdentityAuthenticator.signOut` / `signOutEverywhere`), A4 (Settings) |
| **Q3** | The device key is kept on sign-out; it is destroyed only after a confirmed account deletion, as before | "Preserve device key on sign-out; destroy it only on account deletion." | A2; `IdentityModule` (`onAccountDeleted = key.holder::discard` is the only call) |
| **Q4** | No backend test hook for a fake Google key server; MockWebServer on Android plus the backend's own tests | "MockWebServer plus backend tests; no test-only backend hook." | A1, A2 tests. The Go verifier's key-URL override is an in-process test seam (an unexported field set only by Go tests, loopback or Google only), not a setting of the deployed server |
| **Q5** | Play Integrity left unset for M1; sessions recorded as unverified | "Play Integrity remains deferred/unset for M1." | No Play Integrity change in A1–A5 |
| **Q6** | Google sign-in for the internal-track release and staging *(plan: staging with a shared staging signing key)*; debug builds optional | "Staging and internal release are intended targets; debug optional." | The build value `GOOGLE_SERVER_CLIENT_ID` (A3); a release requires it. **Staging builds are still signed with each machine's debug key:** the shared staging key the plan proposed does not exist yet (an owner-held key, part of the external setup) |
| **Q7** | External setup order: the package name (D2) → the Google Cloud project and OAuth clients → the domain (B3) and staging (R2), including identity's egress to Google → Play (X1, X2, R3) | "External setup follows the approved order, with separate approval for each external action." (and: "Do not interpret approval of Q1–Q7 as approval to create external resources or credentials.") | `GOOGLE-SIGNIN-DEVICE-TEST-CHECKLIST.md` §1; the same order as `AUTH-DECISIONS-2026-11-13.md` decision 8 |

## 2. A2's decisions (owner, 2026-11-20, 03:20 UTC)

Quoted from the owner's approval:

| # | Decision | Notes |
|---|---|---|
| **1** | "Retry policy: maximum 3 attempts, 1-second and 2-second backoffs, approximately 20-second overall deadline." | Made strict by the M1 remediation below |
| **2** | "Add `SessionEndCause.SIGNED_OUT_EVERYWHERE` and initially reuse the existing signed-out message." | A2 reused "You signed out."; A4 gave it its own line, "You signed out of all devices." That wording is new copy, **not yet reviewed by the owner** |
| **3** | "Google Sign-In returns `AlreadySignedIn` when a session already exists. Do not replace the existing session." | Implemented in A2. How the UI treats it is A4's choice, not part of the decision: onboarding continues with the existing session (nothing is asked of Google). The owner may confirm or change that |
| **4** | "Use the development server's test-only OTP sign-in fixture for live logout and revoke-all contract tests, without introducing Google credentials." | `IdentityLiveContractTest` (`+919000000003`, `+919000000004`); run in CI only, never yet |

**Remediation M1 (owner, 2026-11-20, 03:56 UTC):** "enforce the remaining overall deadline on every logout and revoke-all HTTP attempt". Implemented in A2 commits `ac94bf8` and `491aea6`.

## 3. M1's acceptance criteria for this work (proposed, not separately approved)

**As proposed in the plan (§11, 2026-11-14).** The owner approved the plan's decisions Q1–Q7, not these criteria as such; the owner-adopted exit evidence for M1 is OD-10's ([`OD-10-DECISION-2026-11-09.md`](OD-10-DECISION-2026-11-09.md)), and sign-out and revoke-all are in M1 by `AUTH-DECISIONS-2026-11-13.md` decision 6 (OD-14 option B). Proposed:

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

## 5. The owner's security and UI decisions of 2026-11-20

On 2026-11-20 the owner **approved the recommended direction for all twelve open decisions** listed in [`M1-SECURITY-CLOSURE-2026-11-20.md`](M1-SECURITY-CLOSURE-2026-11-20.md) §10, and chose the strategy for decision 7: **"device-key-bound, narrowly scoped idempotent refresh"**. The owner's words are quoted where they add to the recommendation.

| # | Decision (owner, 2026-11-20) | What it approves | Recorded in |
|---|---|---|---|
| 1 | **Google branding** | "use official Google branding after checking the applicable guidelines and document the source" | this record; A02g |
| 2 | **The new copy as a batch**, including the Google refusal line R-A | The wording in the outstanding-decisions report §2, with R-A for the refusal | closure §4.1 |
| 3 | **The offline sign-out line** O-A | A notice line when the server did not confirm a sign-out | closure §4.2 |
| 4 | **O17 / ADR-0038**, option 3 | Session-bound access tokens checked by edge-api; fail closed (D-2), a cache of about 5 seconds (D-3), before M2 (D-4) | ADR-0038 |
| 5 | **F1: A + B + E**, with the URL hardening | "Do not sign users out merely because a proof was refused. Only treat a confirmed device-key mismatch as evidence…"; clock-skew handling; server monitoring and configuration validation | closure §5 |
| 6 | **R1: proof-first refresh and deletion** | "Validate the device proof before processing refresh-token reuse. Preserve theft detection for legitimate, authenticated reuse scenarios." | closure §6 |
| 7 | **Lost refresh response: device-key-bound, narrowly scoped idempotent refresh** | "Bind recovery to the same device key and the relevant refresh operation. Prevent arbitrary replay, cross-device recovery and token disclosure. Preserve refresh-token rotation and theft detection." **Not** "a broad grace period that accepts arbitrary previous tokens" | ADR-0039 |
| 8 | **N1 stays deferred**, as a mandatory prerequisite before web account deletion is enabled | | `ACCOUNT-DELETION.md` dated note |
| 9 | **Account recovery for M2:** Google's own recovery and passkeys; recovery codes only with safeguards; a deletion path for unreachable accounts | "Do not activate recovery services or change production account flows yet." | ADR-0040 (architecture; not implemented) |
| 10 | **An existing session at the sign-in step** | "never replace the existing session; clearly communicate its state and offer an explicit sign-out action" | A02g |
| 11 | **OD-12** | Independent human review **remains mandatory** before merging identity changes. **Not done.** | — |
| 12 | **External setup order** unchanged (D2 → Google Cloud/OAuth → B3/staging → Play), each step approved separately | | Q7 |

**What is the owner's and what is not.** The table records the **directions** the owner approved. The technical design that implements them (protocol fields, windows, cache bounds, migrations, error mappings, retry counts) is **Claude Code's proposal under that approval**, recorded in the ADRs and marked there as "proposed implementation detail". Where a detail changes something user-visible or security-relevant beyond the approved direction, the ADR lists it as needing the owner's or the reviewer's confirmation.

**Still required before any of it merges:** the OD-12 independent human review; CI on the exact heads; the owner's approval to push and to merge each branch. None of these is done.
