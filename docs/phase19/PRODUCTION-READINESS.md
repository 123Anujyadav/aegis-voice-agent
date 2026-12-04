# Production readiness tracker

- **As of:** 2026-11-09 (F28: the auth path's coverage is reported by `identity-postgres`, report only; before it, the Lily AI visual port, #267: F26's screen text done; test evidence of #262–#265 and F28 added; F27 updated; before them: completion criteria adopted under OD-10 in #261, F12 fixed under OD-15 in #260, M8 passed, the device session's final cleanup recorded, F27 added, F3 fixed under OD-13 in #258), on `main` `61b7a10` (`61b7a102bda6a06a2cd64962869b5976a23dc0e4`) of 2026-11-09 (#264). Entries are updated with each merge.
- **The plan to production, with the external dependencies, owner actions and exit evidence:** [`PRODUCTION-READINESS-PLAN.md`](PRODUCTION-READINESS-PLAN.md) (2026-11-05).
- **Verdict: not production-ready.** Nothing has been deployed anywhere, only M1, M2's Airtel run, M6 (accepted with a recorded finding), M7 and M8 have passed, on one physical phone (§3.5), and no Play release exists. Builds and CI passing are not readiness (§1).
- **Method:** every entry cites the code, test, workflow or document it rests on. It comes from an audit of the repository at `7f60bac`, re-checked against each later merge. Nothing is estimated, and there are no percentages.
- **IDs:** task and blocker IDs are the ones defined in [`ROADMAP-INVENTORY.md`](ROADMAP-INVENTORY.md) (C, T, OD, L, E, X, H) and [`EXTERNAL-DEPENDENCIES.md`](EXTERNAL-DEPENDENCIES.md) (O). This document does not redefine them. F-numbers are this document's own findings (§4).
- **Reviews:** the findings in §4 come from an AI-performed review. They are not an independent human review (`ARCHITECTURE_FREEZE.md` §6.1).

## 1. Evidence levels

| Level | Means | Where it exists today |
|---|---|---|
| **Implemented** | Code on `main` | Most areas (§2) |
| **Automated tests** | Run in CI on every relevant PR and on `main`: unit, Robolectric, real PostgreSQL, and the live contract against local binaries | Backend; Android JVM and Robolectric tests; `android-identity-contract` |
| **Emulator** | The instrumented tests (`app/src/androidTest`) on an Android emulator: in CI by `android-device-tests.yml` (#206, `bba198d`), or by hand | Screening, the network-permission check, the Keystore key, and sign-in, refresh and edge-api `GET /v1/me` with real Keystore keys against a local HTTPS fake of identity (`SessionOnDeviceTest`, #207). Not against real hosts |
| **Physical device** | Any run on a real phone | **M1, M2 on Airtel only, M6** (accepted with a recorded finding), **M7 and M8** passed: one phone, one carrier (§3.5) |
| **Staging-verified** | Exercised on deployed staging hosts | **None.** No staging hosts exist (X5) |
| **Production-verified** | Exercised in production | **None** |

A runbook is not evidence that an operation works. Every runbook in `docs/runbooks/` says it has not been exercised.

## 2. Summary

| # | Area | Implemented | Automated tests | Emulator | Physical device | Staging | Production |
|---|---|---|---|---|---|---|---|
| 1 | Authentication and account lifecycle | Yes, except SMS delivery | CI | — | None | None | None |
| 2 | Android session and edge-api integration | Yes | CI | `SessionOnDeviceTest` (#207): API 35, 26 and 28 in CI | None | None | None |
| 3 | DPoP and device-key security | Yes | CI | Keystore key test | None | None | None |
| 4 | Phone verification and calling permissions | Partly: no code can be delivered (E2) | CI | Role tests | None | None | None |
| 5 | Call screening and reliability | Yes, on-device prefilter | CI | Instrumented and manual cases | **M1 passed; M2 passed on Airtel only; M6 accepted with a recorded finding; M7 and M8 passed:** one phone | n/a, on-device | None |
| 6 | Account deletion and data erasure | In-app yes; web flow built but dormant | CI | — | None | None | None |
| 7 | Backend security and API correctness | Yes, with gaps (§3.7) | CI | n/a | n/a | None | None |
| 8 | Infrastructure, deployment and observability | Templates only | Partial | n/a | n/a | **Nothing deployed** | None |
| 9 | Android compatibility and performance | Yes, with a baseline profile (startup gain unmeasured) | CI: the minified build | API 35, 28 and 26 in CI | None | n/a | None |
| 10 | Automated tests and failure recovery | Yes | CI | #206, `bba198d` | None | None | None |
| 11 | Play Store, privacy and release validation | Bundle build only | CI with a throwaway key | — | None | Never run for real | None |

## 3. Areas

Each area lists the evidence, then the remaining blocker and what it depends on, then the next concrete action.

### 3.1 Authentication and account lifecycle (identity)

- **Implemented:**
  - OTP request and enrolment with a device proof;
  - refresh with rotation and reuse detection;
  - per-number rate limits and lockout;
  - strict input limits, per-request deadlines and panic recovery (`services/go/identity/internal/httpapi`, `internal/app`).
  - Session lifetime is a fixed 24 hours (`internal/app/identity.go`, `ExpiresAt`).
- **Automated tests:**
  - unit, HTTP and real-PostgreSQL suites (`identity-postgres.yml`, including the identity-to-edge lifecycle test);
  - the Android client's live contract (`android-identity-contract.yml`);
  - the repeated shuffled race run (`hardening.yml`, #206, `bba198d`).
- **Emulator:** `SessionOnDeviceTest` (#207): enrolment and refresh signed by a real Keystore key, the session sealed by a real Keystore AES key, against a local HTTPS fake of identity. Passed on API 35, 28 and 26 in CI. Not against a real identity host
- **Physical device:** none.
- **Staging and production:** none.
- **Blocker:**
  - **C2/E2:** there is no SMS provider, so every code request answers 503;
  - C4 (Play Integrity dormant); C9/OD-1; C12; C13;
  - O3, O4 (session lifetime), O5;
  - H1 (ADR-0032, Proposed).
  - Depends on the owner choosing an SMS provider and completing DLT registration.
- **Next action:** the owner chooses the provider (E2). Then C2 implements the adapter against the contract from #198.

### 3.2 Android session and edge-api integration

- **Implemented:**
  - an encrypted session store and single-flight refresh (`IdentityAuthenticator`);
  - cold-start routing and the A73 notice (C16, #202);
  - session confirmation with `GET /v1/me`, at most hourly and never at launch, where a temporary failure never signs the user out (C17, #203);
  - a Keystore failure while signing keeps the session instead of crashing (C18, #204, `d6cfa8d`);
  - a session file that is not valid DataStore data is replaced with an empty one, so the phone can store a session again; the user signs in again (F3, OD-13, #258).
- **Automated tests:**
  - JVM and Robolectric suites in `pr-android`;
  - `SessionStoreCorruptionTest` (real DataStore files on the JVM) and `SessionFileCorruptionTest` (the app's real session delegate under the authenticator, on Robolectric), #258;
  - `SessionCheckWiringTest`, which runs the real authenticator and edge client against local servers;
  - the live contract (`EdgeLiveContractTest`).
- **Emulator:** `SessionOnDeviceTest` (#207): enrolment, refresh, a restart and edge-api `GET /v1/me` with a token-bound proof, on API 35, 28 and 26 in CI; local fakes, not real hosts
- **Physical device:** none.
- **Staging and production:** none (T3 is blocked on X5 and E2).
- **Blocker:**
  - **F1:** a refused refresh proof signs the user out. Proposed in [`F1-REFRESH-PROOF-REJECTION.md`](F1-REFRESH-PROOF-REJECTION.md); high-risk, so it needs the owner and OD-12.
  - F8: there is no sign-out action (owner).
    - **Update 2026-11-20:** decided as OD-14 option B (owner, 2026-11-13; `AUTH-DECISIONS-2026-11-13.md`). Backend merged (G3, #322); Android sign-out and sign-out of all devices built in A2–A4 on local branches, **not pushed or merged**, not yet reviewed under OD-12, and not tested on a phone (S5, S6, S9). F8 stays open until they are merged and S5, S6 and S9 pass.
  - (F3, a corrupt session file never recovered: **fixed** in #258 under the owner's OD-13 decision of 2026-11-07.)
- **Next action:** the owner decides F1 (H7) and F8 (OD-14). (**2026-11-20:** OD-14 is decided, option B; F8's next action is now pushing, reviewing (OD-12) and merging A2–A4, then S5, S6 and S9 on phones.) T3 waits on X5 and E2.

### 3.3 DPoP and device-key security

- **Implemented:**
  - a non-exportable Keystore P-256 key, in StrongBox when available, destroyed after a confirmed deletion;
  - server checks of `htm`, `htu`, `ath`, `iat` and `jkt`;
  - a shared PostgreSQL replay store that fails closed (`packages/go/dpop`, `services/go/edge-api/internal/auth`);
  - edge-api per-request deadlines, so a stalled replay store answers 503 (C19, #205, `4a78f97`).
- **Automated tests:**
  - Go unit tests and real-PostgreSQL replay tests across instances;
  - Android unit tests;
  - the race runs (#206, `bba198d`).
- **Emulator:** `DeviceKeyKeystoreTest`.
- **Physical device:** none. Real StrongBox hardware has never been exercised.
- **Staging and production:** none. Key rotation has never been exercised (T5, E3).
- **Blocker:**
  - E8 (no external cryptography review);
  - C10/O17/H2 (access tokens are not revoked);
  - O1/H4.
- **Next action:** the owner arranges the external review (E8). T5 waits on staging.

### 3.4 Phone verification and calling permissions

- **Implemented:**
  - the onboarding flow;
  - the screening-role request (A09b);
  - `READ_CONTACTS` as the only contacts permission;
  - the release permission list, pinned and checked in CI.
- **Automated tests:**
  - ViewModel and Robolectric screen tests;
  - the release permission check.
- **Emulator:** the role tests (`ScreeningRoleStatesTest`) and `NetworkPermissionTest`.
- **Physical device:** none.
- **Staging and production:** none.
- **Blocker:**
  - **E2:** no one can receive a code;
  - OD-1/C9; L6.
  - The notification permission (A09a) is not implemented. The app posts no notification today.
- **Next action:** E2, as in §3.1.

### 3.5 Call screening and reliability

- **Implemented:**
  - an on-device prefilter in `CallScreeningService`, which fails open on error and is exported only to the system;
  - caller lists in `noBackupFilesDir`;
  - recovery from a corrupt list.
- **Automated tests:** the prefilter, list store and role-watch unit tests.
- **Emulator:** the instrumented screening tests, and 14 manual cases on an API 35 emulator (`ANDROID-SCREENING-DEVICE-VALIDATION.md`). API 28 also ran by hand.
- **Physical device:** **M1 passed** on a Redmi 9 Power (Android 12, Airtel), on the `627e571` debug build, 2026-11-06 ([session record](DEVICE-TEST-SESSION-2026-11-05-redmi9power.md)):
  - a blocked number that is not a saved contact did not ring; Telecom shows the app's service bound and the call rejected and logged (`TC@198`); the Phone app shows "Blocked call";
  - the evidence is redacted and kept outside the repository, with its SHA-256 in the record; the images are camera photos, not screenshots;
  - **a saved contact rang while contacts access was denied** (M1's attempt 1): Android's documented behaviour (M6's setup), seen on this phone only;
  - **M6: Accepted with finding — Passed on a later attempt; the initial attempt failed (TC@218); root cause inconclusive.** (owner, 2026-11-07). On the initial attempt (`TC@218`), Android consulted the app for a caller saved twice in contacts, without contacts access, and the call was blocked: the phone did not ring. Three subsequent calls matched Expected, the latest an owner-approved retest (`TC@222`, 11:13): Android recognised the contact, did not consult the app, and the phone rang. Why Android's contact check differed on the first call is not established (root cause inconclusive), and the acceptance does not show the same behaviour on other devices or carriers. No further diagnostic calls are authorised. **The owner approved revised notice wording**, "Contacts may be allowed to ring without being checked by this app. To help block numbers saved in your contacts, allow contacts access.", now in the English source; the five translations are pending human translation;
  - **M7 passed**, 2026-11-07 (`TC@228`, #253): with contacts access granted through the app, a call from X, saved as a contact, did not ring. Android reported "contact exists", the app was consulted and rejected the call, and the Phone app shows "Blocked call". Evidence redacted and kept outside the repository, with its SHA-256 in the session record (§3h). **After M7, contacts access was revoked and the two test contacts deleted; the unredacted originals were deleted** (session record §4a). The role, the blocklist entry and the app stay until the session ends;
  - **M8 passed**, 2026-11-07 (`TC@233`, `TC@234`): with Google Phone holding the call-screening role, a call from X rang and CallScreen was not consulted; the Calls feed showed the F14 banner with the exact text; "Switch back" returned the role; the next call was rejected by CallScreen and logged as blocked. Evidence redacted and kept outside the repository, with its SHA-256 in the session record (§3i). On MIUI the role is changed on Android's standard Default apps screen;
  - the Calls feed's "No call data yet" is by design in this build (no call records exist) and is not evidence.
  - **The session ended on 2026-11-07 with the final device cleanup** (session record §4b): the app uninstalled with its blocklist, no app holding the call-screening role, contacts access denied, forwarding off, Google Phone still the default dialer, and USB debugging and developer options turned off by the owner (owner-confirmed; `adb` cannot check them once USB debugging is off).
  - **M2 passed on Airtel only**, 2026-11-07: the caller heard "The number is currently busy." for about 2 s, then the call ended by itself, with no voicemail and no ringing on. **M2 is not complete:** Jio, Vi and BSNL are not run (no SIMs).
  - No other case and no other carrier has been tested (T2).
- **Staging and production:** none.
- **Blocker:**
  - **T2**, blocked on X3 (a phone) and X4 (SIMs);
  - C7/OD-2/H3; C8/X4; OD-3. (OD-11 closed by #245, 2026-11-05: the F14 banner now says "On-device blocking is off. …"; device evidence on `770cde3`: API 35 27/27, API 28 23/23, API 26 23/23, each with the R8 build's functional tests and launch check (runs 41969917154, 41969920931, 41969924508).)
- **Next action:** M11 and M12, in a new session on a phone, with the owner's approval: the session phone was cleaned up on 2026-11-07, so the app must be reinstalled and USB debugging turned back on. M2 on Jio, Vi and BSNL, M9 and M10 need other SIMs or phones (X3, X4).

### 3.6 Account deletion and data erasure

- **Implemented:**
  - in-app deletion (Settings);
  - erasure in identity (migration `0008`);
  - the web deletion flow, built but dormant (`0009`);
  - the device key destroyed after a confirmed deletion;
  - app data excluded from cloud backup and from device-to-device transfer (C21, #207, `3ef3b84`);
  - an unreadable stored session no longer crashes the deletion screen: it shows "not signed in" and deletes nothing (#207, `3ef3b84`).
- **Automated tests:**
  - unit, HTTP, real-PostgreSQL and end-to-end lifecycle tests;
  - the live contract (`IdentityLiveContractTest.accountDeletion`);
  - `DataExtractionRulesTest`.
- **Emulator and device:** none.
- **Staging and production:** none. `ACCOUNT-DELETION.md` records that deletion has never run against a live server.
- **Blocker:**
  - **C1/E10:** the web deletion page Play requires;
  - C3/O13;
  - residual risks R1, R2, R4 and R6, and D1–D9 (O9–O17);
  - C15/O12.
- **Next action:** the owner decides E10 (the frontend stack and domain for the web page).

### 3.7 Backend security and API correctness

- **Implemented:**
  - **identity:** strict input, fixed error text and deadlines;
  - **edge-api:** DPoP-only authentication, refusal to start without it, security headers and request deadlines (C19).
- **Automated tests:** on every PR:
  - gitleaks;
  - govulncheck, golangci-lint and pip-audit;
  - the Android dependency audit (F9, #206, `bba198d`: OSV-Scanner 2.7.0, 133 release libraries, no advisories);
  - Dependabot.
- **Staging and production:** none.
- **Blocker:** C13/E6: there is no per-source rate limiting, and edge-api has none at all.
- **Next action:** routine: decide where edge-api's limiter sits once E6 (the edge or proxy) is chosen. Until then, limits in-process only.

### 3.8 Infrastructure, deployment and observability

- **Implemented:**
  - only a generic Kubernetes template (`infra/k8s/base`);
  - a Go Dockerfile whose builder image is pinned by tag and digest (OD-16, 2026-11-10);
  - local Compose.
  - There is no Terraform.
  - identity and edge-api expose metrics; tracing goes to a log exporter only.
- **Automated tests:**
  - `container-images.yml` (#206, `bba198d`) builds the identity and edge-api images on every relevant PR and checks them: non-root, the static binary starts in the scratch image, the commit is logged, and each behaves as documented with no configuration. Nothing is pushed.
  - Nothing deploys anything.
  - No alert rules exist anywhere. Under Accepted ADR-0013, dashboards and alert rules are operator artefacts kept outside this repository, so they wait on E5 (the observability backend). The signals they need exist: for example `identity_security_audit_failures_total`, which identity's code says should page.
  - **Base images (OD-16, owner decision 2026-11-10; `docs/hardening/DEPENDENCY_AUDIT.md` §13):**
    - **The Go builder image** (`docker/go/Dockerfile`, both build stages) is pinned by tag **and** digest, `golang:1.26.10-alpine3.23@sha256:78e7f1e4…7f43`, verified against the registry and the Docker Hub API. Dependabot opens version-update PRs for it (patch releases only, one at a time), and `container-images.yml` builds and smoke-tests every one. The shipped images are `FROM scratch`, so no base-image OS package ships.
    - **The Python image** (`docker/python/Dockerfile`) stays **security updates only**: no CI job builds or tests it.
    - Renovate is not installed.
- **Staging and production:** **nothing deployed.**
- **Blocker:**
  - X5, E3, E4, E5;
  - `INTERNAL-TESTING-SETUP.md` B1 and C1. The per-service manifests are in owner-held, uncommitted work.
- **Next action:** the owner chooses the staging account and budget (X5) (F12, OD-15, is decided and fixed in #260; identity's manifests must set `CS_IDENTITY_ENVIRONMENT` in the pod specification, `INTERNAL-TESTING-SETUP.md` C3). How base images are kept current is decided (OD-16, 2026-11-10) and implemented: Dependabot for the Go builder image, with digest pinning.

### 3.9 Android compatibility and performance

- **Implemented:**
  - minSdk 26, compile and target SDK 36;
  - R8 and resource shrinking on release and staging;
  - a baseline profile (F10, [`BASELINE-PROFILE.md`](BASELINE-PROFILE.md)): 16,450 rules recorded on an emulator from cold start to the sign-in entry, merged and R8-rewritten into the release builds, and installed by `profileinstaller` (checked on an Android 9 emulator). Its startup gain is not measured.
- **Automated tests:** the minified staging build and an "R8 actually minified" check.
- **Emulator:** in CI (`android-device-tests.yml`), all on the default emulator profile (320×640, 1536 MB):
  - API 35: 19/19 on #207's head `ad2e51a` (run 41291943846; merged as `3ef3b84`) and on `3e16208` (#209, run 41327024741);
  - API 28 (Android 9): 15/15 in 3 of 3 runs on `3e16208` (#209), and again in 3 of 3 runs on `eaf550b` (#211: runs 41332401211, 41332404100, 41332406795) after a second symptom of the same keyboard race was fixed (F13);
  - API 26 (Android 8.0, minSdk): 12/12 on `bba198d` (run 41290918130, the first run at minSdk), 15/15 on `3e16208` (run 41327021294) and 15/15 on `eaf550b` (run 41332409322).
  - **The R8-minified staging build** (#211): launched on API 35 (run 41332404494), API 28 ×3 and API 26 on `eaf550b`, alive after 15 s, no fatal exception, window on screen. A launch smoke check, not a test of features.
  - **Functional tests of the minified build** (#213, `android/test-minified`): a separate test APK drives the installed R8 app through UI Automator. Cold start and the splash's routing; Welcome, SIM detection and the sign-in entry; Back; Home and relaunch; rotation; and after every test, the app's own log searched for fatal exceptions, missing classes or methods, initialiser, serialization and Dagger failures. 3/3 on API 26 (run 41384251339) and API 28 (run 41384254613) on `c38eabb`, and on API 35 in #213's own run. **Not reachable on the minified build:** Protection and the caller lists come only after sign-in, which needs identity hosts the app trusts (X5); `:app`'s instrumented tests cover them on the debug build.
  - **The owner's language decisions** (2026-11-04), on API 35, 28 and 26 with the R8 functional tests and launch check:
    - #237 (D3, D4, D7): 25, 21 and 21 instrumented tests (runs 41882585903, 41882262067, 41882269715);
    - #239 (D6, the Back arrow): 26, 22 and 22 (runs 41883776323, 41883783053, 41883791206).
  - By hand earlier: API 35 and API 28.
- **Physical device:** none.
  - API 36 has never run on any device.
  - The minified build has run only as a launch smoke check on emulators (#211), never on a phone.
- **Staging and production:** none.
- **Blocker:**
  - X3 (a physical phone), which also measures the baseline profile's startup gain.
- **Next action:** after X5, run the minified functional tests signed in, through Protection and the caller lists. Meanwhile: none routine in this area.

### 3.10 Automated tests and failure recovery

- **Implemented:**
  - CI workflows for Go, Python, Android, contracts, security, real PostgreSQL and the Android live contract;
  - the required checks `ci-gate` and Build & Test (strict);
  - the device-test job retries the emulator system-image download, three attempts at most (#240, `2254c10`), after two runs failed before any test on a truncated download.
- **Automated tests:**
  - fail-closed tests: store outages, replay-store failure, unavailable dependencies, a stalled replay store (C19);
  - the race runs over the auth path (C20, #206, `bba198d`);
  - instrumented tests on an emulator (#206, `bba198d`);
  - **direct tests of shared building blocks** (2026-11-09):
    - the `application/problem+json` wire contract the Android clients parse, and the edge span's writer (`packages/go/middleware`, #262);
    - the service lifecycle every Go service runs on, `Service.Run` and `HTTPRunner` (`packages/go/platform`, #263);
    - the removal of connection detail (user, host, database, the server's message) from real `pgconn` errors (`packages/go/pgshared`, #264).
  - Each was mutation-checked. A start-up test flake from #260 (two free-port calls returning one port) is fixed in #265.
  - **evalstore's real-PostgreSQL suite runs in CI** (2026-11-09, `evalstore-postgres.yml`, `tools/scripts/evalstore-postgres-tests.sh`). Until now 14 of its 15 tests skipped in CI because nothing set `AEGIS_EVALSTORE_DSN` (`docs/phase15/READINESS_AUDIT.md` §10.18.3, which proposed exactly this). It is a copy of the gateway's job with two differences (module and variable), on a throwaway pinned PostgreSQL, **failing on any skip**; not a required check, and the gateway's D8 files are unedited. First local run: 27 passed (with subtests), 0 skipped.
- **Staging and production:** none.
- **Concurrency correctness** is covered:
  - **Refresh rotation:** concurrent refreshes rotate exactly once in the service (`app/refresh_race_test.go`, `app/refresh_proof_test.go`). On real PostgreSQL, rotation is a compare-and-swap that holds across two store instances (`pgstore/contract_test.go`, `ReplaceSessionIsACompareAndSwap`).
  - **OTP:** concurrent validation consumes a code once, and concurrent wrong guesses are all counted (`app/otp_race_test.go`).
  - **Real PostgreSQL:** races between erasure and sign-in (`pgstore/erasure_signin_race_test.go`), and housekeeping across replicas (`pgstore/housekeeping_test.go`).
- **Blocker:** there are no load, chaos or fault-injection tests for identity or edge-api. Load figures mean something only on representative hosts (X5); a shared CI runner would give numbers that measure the runner.
- **Next action:** after X5, a load and failover test against staging. **Its targets (readiness/availability, p95 latency, failover/recovery, load test): OPEN — to be defined and approved separately before M2** ([OD-10 record](OD-10-DECISION-2026-11-09.md) §6).

### 3.11 Play Store, privacy and release validation

- **Implemented:**
  - `release-android.yml` builds and checks a signed bundle in the `play-release` Environment, without uploading;
  - the same script runs in CI with a throwaway key;
  - `allowBackup="false"` and data-extraction rules (C21).
- **Automated tests:** the release script in CI with a throwaway key.
- **Staging and production:** **never run for real** (no secrets, X2).
- **Blocker:**
  - X1, X2 (the Play Console and the upload key);
  - C1/E10;
  - L1–L6: the privacy policy, Data safety and the other legal items, none written;
  - OD-8.
- **Next action:** the owner creates the Play Console account and upload key (X1, X2) and engages legal (L1–L6).

## 4. Findings from the audit

Defects and gaps found on 2026-11-01 that the inventory did not track. **Class** as in the inventory: R (routine, Claude Code may do it), O (owner decision), H (high-risk: owner and an independent human review).

| # | Finding | Evidence | Class | Status |
|---|---|---|---|---|
| F1 | **A refused refresh proof signs the user out, whatever the reason:** a wrong phone clock, a server `htu` misconfiguration, or another key. Identity itself ends nothing on a refused proof | [`F1-REFRESH-PROOF-REJECTION.md`](F1-REFRESH-PROOF-REJECTION.md) | **H** | **Proposed** (H7): A + B + E. Not implemented |
| F2 | **A Keystore failure while signing a proof crashed the app** | `IdentityClient.kt` | R | #204, `d6cfa8d` |
| F3 | **A corrupt session file is never recovered.** There is no `corruptionHandler`; outside the splash, enrolment would always fail to store | `core/datastore/.../AndroidSessionStorage.kt`; `EncryptedSessionStore.read` | O (it would delete the stored session) | **Fixed (#258).** OD-13 decided by the owner on 2026-11-07 ([record](OD-13-DECISION-2026-11-07.md)). The session DataStore's `sessionStoreCorruptionHandler` replaces a file that is not valid Preferences data with an empty one: the store reads Absent, the app starts at onboarding as before with no new notice, and a new sign-in stores its session. Records that parse but cannot be opened still take the Unrecoverable path; other I/O errors still throw; no key is touched. The crash guards stay: the splash (#202) and the deletion screen (#207, `3ef3b84`) |
| F4 | **edge-api had no per-request deadline** | `packages/go/platform/server.go` | R | #205, `4a78f97` |
| F5 | **The repeated race runs excluded identity and edge-api** | `.github/workflows/hardening.yml` | R | #206, `bba198d` |
| F6 | **Instrumented tests never ran in CI** | `pr-android.yml` (compiles only) | R | #206, `bba198d` |
| F7 | **No `dataExtractionRules`:** on API 31+, `allowBackup="false"` does not stop device-to-device transfer | `AndroidManifest.xml` | R | #207, `3ef3b84` |
| F8 | **No sign-out action in the UI.** `IdentityAuthenticator.signOut()` has no production caller | `ANDROID-DATA-INVENTORY.md` | O (UX) | Open (OD-14) |
| F9 | **No vulnerability scan of the Android dependencies**, only Dependabot alerts | `.github/workflows/` | R | #206, `bba198d`: OSV-Scanner 2.7.0, 133 release libraries, no advisories |
| F10 | **No baseline profile**, although `profileinstaller` is a dependency | `android/settings.gradle.kts` | R | Generated on an emulator and committed (`android/baselineprofile`, [`BASELINE-PROFILE.md`](BASELINE-PROFILE.md)); installation checked on an emulator. Startup gain unmeasured until a physical device (X3) |
| F11 | **Identity does not audit a refresh with the current token and another key's proof,** the signature of a stolen token used without the key | `acceptRefreshProof` (`identity.go`) | H (part of F1 option E) | Proposed with F1 |
| F12 | **identity started with no configuration reports ready.** With no `CS_IDENTITY_*` variable it boots "inactive": no application port, and `/readyz` answers **200** ("degraded"). It fails closed, since nothing is served, but a production pod that lost its configuration would pass its readiness probe. edge-api refuses to start instead. Shown by the image smoke check | `services/go/identity/cmd/server/identity.go` (`configureIdentity`, `errIdentityInactive`) | O (it changes identity's documented activation contract) | **Fixed (#260).** OD-15 decided by the owner on 2026-11-09 (option A; [record](OD-15-DECISION-2026-11-09.md)). When the platform's `Environment` (`CS_IDENTITY_ENVIRONMENT`) is `staging` or `production` and no activation variable is set, `configureIdentity` returns `errIdentityRequired` before any port is bound, and the process exits 1. Development, an unset tier and an empty one keep the inactive skeleton; partial, invalid and valid configurations are unchanged. Checked by unit, process and image smoke tests. **Accepted limit:** the tier defaults to `development` when unset, so a pod that lost it as well is not caught; identity's pod specification must set it apart from its Secret (`INTERNAL-TESTING-SETUP.md` C3) |
| F13 | **`ProtectionListsTest` failed intermittently on the API 28 emulator.** Cause, from device logs and full screen dumps: a **test race**. The field's keyboard can still be arriving after the test types, and `Espresso.closeSoftKeyboard()` does nothing until it is visible. Two symptoms: a Back that closed the late keyboard instead of navigating (3 of 12 runs before #209), and a tap computed before the keyboard panned the window (`ADJUST_PAN`), which landed on the sheet's scrim and dismissed it without moving the entry (run 41330429579, after #209). Not an app defect. Found by the CI emulator (F6) | `ProtectionListsTest`; runs listed in #209 and #211 | R | Fixed in the test: #209 settles the keyboard before Back; #211 settles it after every text entry. In #211's acceptance runs the settle step met the keyboard in flight after each entry and closed it first |
| F14 | **The four held Dependabot PRs (#182–#185) re-run full CI whenever Dependabot rebases them.** On 2026-11-01 at 15:35 all four were rebased; #184 and #185 alone queued about 186 `pr-go` jobs, and other CI waited behind them for the account's concurrent-job limit | `gh run list` on 2026-11-01; `.github/dependabot.yml` (`github-actions`, no `rebase-strategy`) | O (the PRs are owner-held) | Open (OD-18). Options: decide #182–#185, or set `rebase-strategy: disabled` for that ecosystem. Not changed; their runs were not cancelled. **2026-11-10: both parts done.** The held PRs were decided under OD-18 and merged (#183, #184, #185, #212). The rebase strategy was decided under the owner's delegation of routine repository maintenance: `rebase-strategy: disabled` for `github-actions` only. Branch protection still requires an up-to-date branch, so each PR is updated once before merging and re-checked on that head. The Docker entries keep the default ([packet](OWNER-DECISION-PACKET-2026-11-09.md) §5) |
| F15 | **Six onboarding screens could not be scrolled, so their action was unreachable when the screen was short.** On a 640 x 320 dp landscape emulator the sign-in screen's message and Send button were off screen (API 26, run 41382105701, the minified build). Small screens and large font scales hit the same. Found by the minified-build functional tests | `feature/onboarding` (Welcome, SIM, sign-in, assistant setup, forwarding, setup complete) | R | Fixed (#213): `AegisScreenColumn` keeps the layout when it fits and scrolls when it does not; `OnboardingReachabilityTest` fails 6 of 6 without the scrolling (re-checked in #216 with real text measurement and a not-clipped check) |
| F16 | **Withdrawn: the caller lists' empty and unreadable states were reported cut off at a large font, but that was a test artifact.** `ProtectionLargeTextTest` ran under Robolectric's default (legacy) graphics, which give every glyph a fixed size and ignore the font scale, and its helper failed on any text outside a scrolling container. With real text measurement (`@GraphicsMode(NATIVE)`, #216) and a check that the text is wholly inside the 320 x 480 dp window and clipped by no parent, the old plain-Column layout passes the empty and unreadable checks at twice the font scale | `feature/protection` `CallerListScreen` | R | Not a defect. The one-list layout from #215 stays (it lets the notice and caveat scroll with the entries); the test now measures real text |
| F17 | **With the role-loss banner shown, at twice the font scale on a 320 x 480 dp screen, the Calls feed below it could not be reached**: the banner, the search bar and the filter chips were a fixed header, and "No call data yet" was not displayed. Found by `CallsLargeTextTest` with real text measurement | `feature/calls` `CallsFeedScreen` | R | Fixed (#217): the banner, search and chips are the first items of the feed's one list, with the spacing they had. The old layout fails the test |
| F18 | **At twice the font scale on a 320 x 480 dp screen, voice setup and the voice session could not be scrolled**: voice setup's third voice and its "Saving a voice isn't available yet" button, and the session's Back, were not displayed. Both were plain full-screen Columns. Found by `AssistantLargeTextTest` with real text measurement | `feature/assistant` `VoiceSetupScreen`, `VoiceConversationScreen` | R | Fixed (#218): both use `AegisScreenColumn`, which scrolls when the content does not fit. Without its scrolling the tests fail |
| F19 | **The Calls feed showed a dial-pad floating button that did nothing**, announced to screen readers as "Action". The A20 spec (`docs/ux/android/05-screens-home-history-search.md`) has no such button | `feature/calls` `CallsFeedScreen`, `core/ui` `AegisFAB` | R | Fixed (#219): the button is removed, and `AegisFAB` has no default description |
| F20 | **At twice the font scale, each Settings checklist card squeezed its description into a column 33 px wide** (one letter per line, 1763 px tall), because the status chip sat beside it; and the checklist's list, below a fixed heading, was shorter than one card. Found by `SettingsLargeTextTest` with real text measurement | `feature/settings` `TaskCenterScreen` | R | Fixed (#216): the status chip sits under the card's words, and the heading is the list's first item |
| F21 | **At twice the font scale on a 320 dp wide screen, a bottom-navigation label was not displayed**: the bar had a fixed 80 dp height and sized each tab to its label. Its tabs were also announced without a tab role or selected state, and each icon repeated its label. Found by `SharedComponentsTextTest` with real text measurement | `core/ui` `AegisBottomBar` | R | Fixed (#219): the bar grows with its labels, each tab has an equal share of the width, and each tab is a selectable `Role.Tab` with a decorative icon. The old bar fails the test |
| F22 | **At twice the font scale, the Assistant home's screening card pushed its "Not available yet" status out of view**: the words took the whole row. Found by `AssistantLargeTextTest` | `feature/assistant` `AssistantHomeScreen` | R | Fixed (#218): the status sits under the words. The old Row fails the test |
| F23 | **At twice the font scale on a 320 x 480 dp screen, the A73 signed-out notice's Sign in was not displayed**: the notice was a plain full-screen Column. Found by `SignedOutLargeTextTest` with real text measurement | `app` `SignedOutScreen` | R | Fixed (#220): it uses `AegisScreenColumn`. Without the scrolling the test fails |
| F24 | **The app draws edge to edge, but its screens drew under the system bars.** The top bar's title overlapped the status bar's clock at a large font (design review U1). The tab bar sat behind the navigation bar. The full-screen onboarding columns relied on 24 dp of padding, too little under a taller status bar or a three-button navigation bar | `core/ui` `AegisTopAppBar`, `AegisBottomBar`, `AegisScreenColumn`; `MainActivity.enableEdgeToEdge` | R | Fixed: the top bar (#232); the tab bar, columns, splash and role screen (#234), all through one definition, `WindowInsets.aegisSafeArea`. #232's first attempt (#228) seemed to break a caller-list test; the real cause was that test tapping a row a snackbar covered. JVM tests fail without each fix; `TopBarOnDeviceTest` and `SystemBarsOnDeviceTest` run on API 35, 28 and 26 |
| F25 | **Switching tabs adds to the back stack, so Back returns to the previously shown tab** instead of leaving the app from a tab root, and tabs do not keep independent stacks (`docs/ux/android/02-navigation-graph.md` §2.1, §2.4). Found while adding the top bar's Back arrow (owner decision D6), which mirrors Back as built and so shows on a tab root reached from another tab | `app` `AegisNavGraph.handleTabClick` (`navigate` with no `popUpTo`, `launchSingleTop` or state saving) | O: it changes how navigation behaves, which D6 asked to preserve | **Decided (2026-11-05): Option A**, build the specification; D6 clarified narrowly (`OWNER-DECISION-PACKET-2026-11-05.md` §5). **Fixed (#244):** each tab keeps its own stack, Back on a tab root leaves the app, re-selection never navigates, and Settings has the bottom bar. `TabNavigationTest`, `TopBarOnDeviceTest` |
| F26 | **The product's name is Lily AI** (owner, 2026-11-05), but the app's screens say "Aegis AI" and its launcher label is "CallScreen". A branding cleanup replaces the user-facing names before the worksheets go to any translator, and before the Play listing. Historical records, internal identifiers and accepted ADR history keep their names | `core_ui_app_title`, `onboarding_brand_name`, `onboarding_welcome_title`, `onboarding_phone_subtitle_number`, `settings_deletion_entry_description`, the logo descriptions, `app_name`, `translation_kit.PRODUCT_NAME` | R for the screen text. **The launcher label and Play listing first need trademark counsel** (owner approval): a preliminary public check found other "Lily AI" products | **Screen text done (#267, 2026-11-09, the Lily AI visual port, owner-directed):** the top bar, splash, welcome, phone-verification and deletion texts, the logo descriptions, the logo itself, `translation_kit.PRODUCT_NAME` and the glossary now say Lily AI. **Still open, needing trademark counsel:** the launcher label (`app_name`, "CallScreen"), the launcher icon, the Play listing and the package name |
| F27 | **The nightly `hardening` run of 2026-11-06 failed in the access-token fuzz job, with no crashing input.** `FuzzVerify` (`packages/go/accesstoken`) ran to its five-minute limit (`-fuzztime`), and its count of new interesting inputs rose at 5m0s. At 5m1s it failed with `context deadline exceeded`. No crashing input was written: the step that keeps one found no `testdata/fuzz/` files. The release gate failed with it. The next nightly run (2026-11-07) passed. It is the only failure in the last 200 `hardening` runs (2026-10-24 to 2026-11-07). **Possible explanation, unconfirmed:** the fuzzing engine reached its time limit while still handling a new input, rather than a defect in the verifier. It has not been reproduced or diagnosed. Found by the read-only audit of 2026-11-07. **2026-11-09:** one local five-minute run of `FuzzVerify` (Windows, `-parallel=4`, `main` `3aaeaa3`) passed with no crashing input. One run cannot rule the failure in or out, so the explanation stays unconfirmed | Scheduled run 42201123848 on `9dc23fb` (jobs Fuzz (accesstoken) and Release gate); `.github/workflows/hardening.yml` (the fuzz step and the crashing-input upload) | R (a CI observation; **not a confirmed code defect**) | Open: recorded only. **The release gate and the fuzz step are unchanged.** If it recurs, it is investigated before any change to either |
| F28 | **CI reports no coverage for the auth path.** `hardening`'s coverage job and its 60% floor cover only the AI and voice modules (`AI_MODULES`). That is deliberate: they also drive the benchmarks, whose claims are about the AI plane (`hardening.yml`). identity, edge-api, `accesstoken`, `dpop`, `middleware`, `pgshared` and `platform` are tested on every change, but CI records no coverage figure for them. **Measured locally on 2026-11-09**, unit tests only, without PostgreSQL: `accesstoken` 96.0%, `dpop` 96.9%, identity `app` 94.7%, `httpapi` 95.2%, `bootstrap` 88.5%, edge-api `auth` 88.3%, `middleware` 84.8% (after #262), `platform` 92.9% (after #263), `pgshared` 69.6% (after #264; the rest needs PostgreSQL, and runs in the real-PostgreSQL suites). The gaps found were filled by #262–#264 | `.github/workflows/hardening.yml` (`AI_MODULES`, coverage job); `identity-postgres.yml`; `tools/scripts/identity-postgres-tests.sh` | R | **Reported** (2026-11-09): `identity-postgres` now prints each auth-path package's statement coverage, with real PostgreSQL, in its log and job summary (`COVERAGE_REPORT=1`). **Report only:** no floor, and the figures never fail the job. `hardening`, its 60% floor and the release gate are unchanged. A floor would be a separate decision. **First local run** (Windows, without `-race`, `main` `4078c07`): `accesstoken` 96.0%, `dpop` 96.9%, `middleware` 84.8%, `platform` 92.9%, `pgshared` 75.7%; identity `app` 94.7%, `httpapi` 95.2%, `bootstrap` 90.9%, `pgstore` 80.5%, `playintegrity` 95.6%, `otpdelivery` 100%, `cmd/server` 82.3%; edge-api `auth` 93.3%, `httpapi` 80.0%, `cmd/server` 60.5% (each package's own tests only; the end-to-end test's identity child process is not counted) |

### 4.1 Recommended answers to the owner decisions in this document

These are recommendations from an AI-performed review, offered so that each decision can be taken quickly. Only OD-13's (owner decision 2026-11-07, #258) and OD-15's (owner decision 2026-11-09, #260) are applied; none of the others is.

| Decision | Recommendation | Why | If accepted |
|---|---|---|---|
| **H7** (F1) | Options A + B + E of [`F1-REFRESH-PROOF-REJECTION.md`](F1-REFRESH-PROOF-REJECTION.md) | Identity revokes nothing on a refused proof, so a local sign-out protects nothing; clock skew is the likeliest cause | High-risk: also needs the independent human review (OD-12) |
| **OD-13** (F3) | Give the session DataStore a corruption handler that replaces an unreadable file with an empty one | The record in it cannot be decrypted anyway. The app already clears an unreadable **record** (`STORED_SESSION_UNRECOVERABLE`); this extends that to an unreadable **file**. The user signs in again. *(Correction, 2026-11-07: a record inside a file that does not parse may itself be intact, and its key usable. It is not recovered, by the owner's decision.)* | Routine once decided: one handler and a test with a corrupt file. **Decided and applied:** owner, 2026-11-07 ([record](OD-13-DECISION-2026-11-07.md)); #258 |
| **OD-14** (F8) | A local "Sign out" in Settings that calls `IdentityAuthenticator.signOut()` | It clears the stored session; access tokens expire within 15 minutes. **Caveat:** identity has no logout route, so the server session stays live until its 24-hour expiry, with its refresh token deleted from the phone | Routine for the local action. A server logout route is an identity API change, high-risk, and a separate decision |
| **OD-15** (F12) | When `Environment` is `staging` or `production`, an inactive identity refuses to start | Matches edge-api, and a misconfigured pod then fails its rollout instead of passing readiness | Routine once decided: a bootstrap check and a test. **Decided and applied:** owner, 2026-11-09 ([record](OD-15-DECISION-2026-11-09.md)); #260. The check is in `cmd/server`'s `configureIdentity`, not in `bootstrap` |
| **OD-16** | Allow Dependabot `docker` update PRs, then pin digests | Dependabot is already installed and configured for these directories; Renovate would be a new external app | Routine once decided: a config change and a digest pin |

## 5. Critical path

1. **Internal testing (Play):**
   - E2 (SMS provider and DLT), then C2;
   - X5 with E3 and E4 (staging hosts, keys, database, pins);
   - X1 and X2 (the Play Console and the upload key);
   - OD-10 (what "done" means): **decided 2026-11-09 (#261)**; release milestone M1 is Phase 19's completion, and it is not met.

   All are owner or external items. Then T3 on a physical device (X3).
2. **Production:** everything above, plus:
   - C1/E10 (the web deletion page);
   - L1–L6 (privacy policy, Data safety, legal reviews);
   - E5 (an observability backend) and alerting;
   - T2 (carriers);
   - D1–D9;
   - the high-risk decisions H1–H6 and F1, which wait on OD-12 (an independent human reviewer).
3. **Routine work that can proceed now**, without owner input or paid services: the next actions marked "routine" in §3.

## 6. Product capabilities (owner direction, 2026-11-01)

These seven capabilities belong to the owner's **six-phase product roadmap**, within its existing phases; there is no seventh phase. **The roadmap is recorded in [`../PRODUCT-ROADMAP.md`](../PRODUCT-ROADMAP.md)** (owner-confirmed 2026-11-05): multilingual app and voice, post-call reports and conversation analytics are product Phase 3; memory and continuous learning, Phase 4 (with Phase 2's consent and memory controls); the evaluation pipeline, Phase 1 (infrastructure) and Phase 5 (AI evaluation); safe model improvement, Phase 5. None of them has a task list yet, so none is counted or started here.

Delivery stays Android-first, with platform boundaries kept compatible with a later iOS client: shared logic in plain Kotlin contracts, platform pieces behind interfaces ([`CROSS-PLATFORM-FRONTEND-ASSESSMENT.md`](../architecture/CROSS-PLATFORM-FRONTEND-ASSESSMENT.md)).

| Capability | What exists | Waits on |
|---|---|---|
| **Multilingual (app):** Hindi, English, Tamil, Telugu, Malayalam, Kannada | **Every release screen's words are in string resources:** onboarding (#214), Protection (#215), Settings (#216), the Calls feed (#217), the Assistant tab (#218), the shared components (#219) and the A73 signed-out notice (#220). Each module's `res/values/strings.xml` is the English source of every translation, and a language is added as `values-<code>/strings.xml` files with no code change. Debug-only design previews stay as they are until built for release. The checks (`ReleaseCopyGuardTest` in every `values*` folder, `HardCodedTextGuardTest`, `TranslationConsistencyTest`, the spec-linked copy tests and the large-text tests with real text measurement) and what remains are in [`LOCALISATION.md`](LOCALISATION.md). **No translation exists for Hindi, Tamil, Telugu, Malayalam or Kannada.** A subscriber can choose any of the six (A58l: Android's per-app language on 13+, the app's own setting on 8–12, tested on API 26, 28 and 35); choosing one not yet translated shows English, and the picker says so. Fallback to English is tested with the platform's translated strings, not yet with a real translation of the app. **The release packages exactly the owner's six** (`android/app/release-locales.txt`, read by `localeFilters`; Bengali and Marathi dropped), and CI checks the built staging APK's languages and size against reviewed files (`tools/scripts/android-apk-gate.sh`; the Phase 1 §17 2% size gate, documented before but never implemented, now runs on every Android PR). Typography covers Indic scripts (`docs/design/03-typography.md`) | Translations by owner-approved translators: the translator package (guide, glossary, worksheets, workload: 246 rows and 1,549 words per language) is ready in [`docs/translation/`](../translation/README.md), with the questions to settle first in its `QUESTIONS.md`. **Owner, 2026-11-04:** language UX D1–D9 and translation Q0–Q4 approved ([`OWNER-DECISION-PACKET-2026-11-04.md`](OWNER-DECISION-PACKET-2026-11-04.md)); D3, D4 and D7 built in #237 (`996d555`); D6 in #239 (`4d5f532`); the translation import enforces Q0, Q1, Q3 and Q4 since #238 (`1906101`). No translator is engaged; that needs the owner's further approval. An L-item for legal text |
| **Multilingual (voice)** | ADR-0005 targets Indian English, Hindi and Hinglish, with Bengali, Tamil, Telugu and Marathi as expansion; Malayalam and Kannada are not named | **OD-17:** accepted ADR-0005 (Google Cloud STT v2, Deepgram, Sarvam) and ADR-0007 (ElevenLabs, Cartesia, Sarvam) choose **paid** speech vendors, while the owner's rule is free and open-source only. Verified free alternatives and options: [`SPEECH-PROVIDER-POLICY-CONFLICT.md`](SPEECH-PROVIDER-POLICY-CONFLICT.md). **Owner, 2026-11-04:** all speech-model access and evaluation deferred ([`OD-17-DECISION-BRIEF.md`](OD-17-DECISION-BRIEF.md)) |
| **Post-call reports and the required Android screens** | UX specifies `A27` (post-call summary) and related screens (`docs/ux/android/03-screen-inventory.md`, `04-screens-screening-and-calls.md`). Today the app screens with an on-device prefilter only; no call reaches an agent | Calls through the voice pipeline |
| **Automated evaluation pipeline** | `packages/go/evaluation`, `evalstore`, `evalsubjects`, `docs/evaluation/` | Test recordings with consent; OD-17 option C |
| **Conversation outcome analytics** | `services/go/analytics`, `packages/go/evaluation` | Calls; I7 (identifiers, not content, on Kafka) |
| **Privacy-preserving memory** | `packages/go/memory`, `docs/memory/` (consent is structural, INV-MEM-2) | Consent records (OD-4); I2, I7, I8 |
| **Continuous learning and personalization** | No implementation | Memory, evaluation and consent above; ADR-0012 |
| **Safe model improvement** | `packages/go/governance` | The evaluation pipeline and memory; any training on subscriber data is a personal-data decision (high-risk, OD-12) |

None of these is on the critical path in §5, and none is started by this document.

## 7. Keeping this current

Update this file in the same PR as any change to a status above, as the inventory is. A status moves to "staging-verified" or "production-verified" only with a recorded run: date, commit and host.
