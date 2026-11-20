# M1 identity: security closure and integration readiness (2026-11-20)

- **Scope:** Google sign-in, sign-out and sign-out of all devices for release milestone M1: the merged backend (G1–G3, A1) and the local Android branches A2–A5.
- **Prepared by:** Claude Code under the owner's working authorization of 2026-11-20 (local work only). **AI analysis, not the OD-12 independent human review.** Read-only for all code: **no authentication or session semantics were changed.** Every fix below is a proposal awaiting the owner.
- **Evidence:** read-only code reviews of F1, R1 and N1 (file:line citations below were re-checked by Claude Code for the load-bearing claims); the A2–A4 reviews; local test runs recorded in the PR packages.

## 1. Verdict

| Question | Answer |
|---|---|
| Is A2–A5 ready for CI? | **Yes, once the owner approves a push.** Stack verified (§2); local tests, lint and gates pass. |
| Is it ready for the OD-12 independent human review? | **Yes, as a review package** (§9), with known open decisions listed for the reviewer. |
| Is it ready to merge? | **No.** OD-12 must review first (standing rule for identity changes), CI must pass on the exact heads, and the owner must approve each merge. |
| Is M1 met? | **No.** External setup and physical-device tests (S1–S10) have not started. |
| Any finding that blocks internal testing (M1) on security grounds? | **No critical or high finding.** F1 (sign-out on a refused proof) is the most user-visible risk for testers; R1 and the lost-response reuse (§6.4) are availability risks; N1 is unreachable at M1. |

## 2. Branch and commit audit

- **Remote `main`:** `0122752` (checked read-only with `git ls-remote`, 2026-11-20). No rebase needed.
- **Stack, linear, each branch containing the previous** (verified with `git merge-base --is-ancestor`):

| Branch | Head | Commits on top of the previous | Upstream |
|---|---|---|---|
| `feat/a2-android-auth-orchestration` | `86c03fe` | `84ec4a7`, `ac94bf8`, `d203e90`, `491aea6`, `86c03fe` (on `0122752`) | none |
| `feat/a3-android-credential-manager` | `f0485b1` | `f0485b1` | none |
| `feat/a4-android-auth-ui` | `867f828` | `867f828` | none |
| `feat/a5-auth-docs` | this report's commit | `4ae91b8`, `c7d1161`, and this one | none |

- **Worktrees** `a1`–`a5` and `g3` are intact; the original checkout is untouched.
- **Merge order** must follow the stack: A2 → A3 → A4 → A5 (stacked PRs, or each rebased onto `main` after the previous merges). A3's APK size baseline assumes A2's.

## 3. The decision register (item 8)

- `ANDROID-IDENTITY-DECISIONS-2026-11-14.md` quotes the owner's own wording for Q1–Q7 (2026-11-14) and A2 decisions 1–4 (2026-11-20), marks Q6's shared staging key as the plan's proposal, marks the acceptance criteria as **proposed, not approved**, and marks A4's copy and its `AlreadySignedIn` UI handling as unreviewed choices (`c7d1161`).
- **Two more implied approvals were found and corrected in this change:** the device-test checklist called the criteria "M1's acceptance criteria" (now "the plan's proposed criteria, not separately approved"); the outstanding-decisions report called option A for O17 "an owner-accepted risk" (now "not accepted today").
- No other document in A5 presents a proposal as approved.

## 4. Proposed wording (not applied; owner decisions)

### 4.1 Google sign-in refusal

Today: "This Google account cannot sign in yet." It is the one message for every refusal (owner decision 5): not on the tester list, the hourly cap, an invalid or replayed token. "yet" reads as temporary for all of them.

| Option | Words |
|---|---|
| **R-A (recommended for M1)** | "This Google account cannot sign in to Lily AI. If you were invited to test Lily AI, try again later or contact the person who invited you." |
| R-B | "This Google account cannot sign in to Lily AI." |
| R-C | keep today's line |

R-A is true for every cause, helps a real tester who hit the cap, and reveals nothing an outsider can use (the existence of a test phase is not secret). Owner decision 5 (one message for all refusals) is kept.

### 4.2 Offline sign-out

Today the signed-out notice says "You signed out." whether or not the server confirmed (`IdentityAuthenticator.kt:378` publishes the same cause either way).

- **Proposed words** (shown only when the server did not confirm), under "You signed out.":
  - **O-A (recommended):** "We couldn't reach Lily AI, so your sign-in on our servers ends by itself within 24 hours."
  - O-B (longer): "We couldn't reach Lily AI, so your sign-in on our servers ends by itself within 24 hours. To end it sooner, sign in again when you're online and choose Sign out."
- **Implementation (display only, no change to what is cleared or revoked):** publish a distinct end cause (for example `SIGNED_OUT_ON_THIS_DEVICE_UNCONFIRMED`) when `serverConfirmed` is false; A73 maps it to "You signed out." plus the line above; the session-loss watcher already ignores sign-out causes; `SessionRouting`'s set of sign-out causes must include the new one, so the notice still shows on the deletion screen. Strings, worksheets and the A73 spec follow. Needs the owner's wording; it does **not** change Q2.
- Accuracy: the 24 hours are counted from the original sign-in, so "within 24 hours" is an upper bound, never an understatement.

## 5. F1: a refused refresh proof signs the user out

**Current behaviour (verified).** Identity answers a refused proof with `400 ERR_INVALID_DPOP_PROOF` and **changes nothing** (no rotation, no revocation; `identity.go` refresh checks the proof after the token, then `acceptRefreshProof` checks the key). The app maps it to `InvalidDeviceProof` and **signs out** (`IdentityAuthenticator.kt:479`: store cleared, `SESSION_ENDED`). Since A4 the session-loss watcher then also **clears Credential Manager**.

**Triggers, most likely first.**
1. **The phone's clock:** proofs are valid only with `iat` in [−2 min, +60 s] of server time. A phone more than 60 s fast or 2 min slow is refused on every refresh, and is also blocked from signing in again (enrolment and Google sign-in use the same window; the error shown is generic).
2. **A server URL setting:** `htu` must be byte-equal to identity's configured canonical URL. **New finding:** `dpop.canonicalHTU` (`packages/go/dpop/dpop.go`) accepts any URL equal to Go's own rendering, which keeps an upper-case host or an explicit `:443`, while the app's OkHttp lower-cases the host and drops the default port. Such a setting starts cleanly and then refuses every proof: **every user signed out within about 15 minutes.**
3. **A lost or re-created Keystore key** (the alias silently re-created): the only case where signing out is right.
4. **An intermediary** that strips or rewrites `DPoP` or the body.

**Security impact.** The sign-out protects nothing (a stolen refresh token is useless without the key, whatever the app does) and gives an attacker no new capability; it **turns honest faults into durable sign-outs**. The real signal, "the current token with another key's proof", is not recorded.

**The existing proposal** (`F1-REFRESH-PROOF-REJECTION.md`: A + B + E now, C later, not D) **is still right, and needs updating** for G3 and A2–A4: logout and revoke-all now also end sessions; the harm now includes Credential Manager clearing; clock skew also blocks Google sign-in; a new stored field needs a default (`ignoreUnknownKeys = false`), and an APK downgrade would then sign out; the clock retry runs under the shared lock.

**Fix proposal (owner decision; high-risk; OD-12).**

| Refresh answer | Proposed |
|---|---|
| 401 `ERR_INVALID_TOKEN` | As today: signed out |
| 400 `ERR_INVALID_DPOP_PROOF`, and this phone's key differs from the enrolled one (thumbprint stored at sign-in) | Signed out (also checked before sending) |
| 400 `ERR_INVALID_DPOP_PROOF`, and identity's `Date` header shows the phone's clock outside the window | Correct the proof clock (bounded to ±24 h), **retry once** with a new proof and the same refresh token (provably unspent); a second refusal is final |
| 400 `ERR_INVALID_DPOP_PROOF`, otherwise | **Keep the session** (`Unavailable`); no blind retry |
| A record with no stored thumbprint | Owner choice: today's behaviour, or keep; recommended: today's, plus back-filling the thumbprint on the next successful refresh |
| Server body-format errors (`ERR_MALFORMED_BODY` and similar) | Optional: keep instead of `STORED_SESSION_UNRECOVERABLE` |

Plus: the same clock correction for enrolment and Google sign-in; a "check your phone's date and time" hint (copy); on the server, a reason label on the refusal metric and an audit event for "current token, another key's proof" (E); **refuse a non-canonical host or explicit default port in `checkCanonicalURLs`** (config hardening). Tests: the plan in the F1 assessment (unit, live contract with a real stale proof, Go cases for future `iat`, replayed `jti`, bad signature). Residual: a wrong `htu` setting leaves users signed in but unable to refresh until fixed (needs E's alert); a stuck session is bounded by the 24-hour session (revisit if O4 lengthens sessions).

## 6. R1: refresh and deletion handle token reuse before checking the proof

**Current order (verified).** Refresh and account deletion compare the refresh token, and on a superseded token **revoke the session and audit `EventRefreshTokenReused`** (`identity.go` `refreshMismatch`), **before** verifying the DPoP proof. A failed lookup of the superseded table also takes the revoke path. Logout and revoke-all (G3) are proof-first: a refused proof revokes nothing.

**What it enables.**
- **Forced sign-out without the key:** with a session id and **any one superseded refresh token** of that session (no key, no valid proof; `DPoP: x` passes the HTTP layer), `POST /v1/token/refresh` or `/v1/account/delete` revokes that one session. One-shot per session; no data exposed; no access gained.
- **False theft alarms:** the reuse metric is ADR-0010's exfiltration alarm; unauthenticated requests can raise it, and concurrent ones audit more than once (the revocation is unconditional). A store timeout turns a never-held token into a "reuse" too.
- **Small oracles:** with a bad proof, a current token answers 400 and a superseded one 401; a deletion receipt is read before the proof.
- **Deletion itself is safe:** nothing is erased without a valid proof and the enrolled key.

**Concurrency.** No wait cycle among refresh, deletion, logout and revoke-all (account lock first for multi-row paths; single-row paths never wait while holding). The swap re-checks revocation under its row lock. Imperfect: duplicate reuse audit events under concurrency.

**Fix proposal (owner decision R1; high-risk; OD-12).** Make refresh and deletion proof-first like G3: verify the proof **and** the session's key first; a refused proof answers 400 and changes nothing; only then compare the token (superseded with a valid proof → revoke this session + one audit event via a conditional revoke; never-held → 401); re-assess Play Integrity only after the token check. Optional: verify the proof before reading the deletion receipt; an expected-key variant of `dpop.Verifier` so another key's proof reserves nothing (touches `packages/go/dpop`). No migration. Tests: the existing reuse tests that use a garbage proof invert; new unit, real-PostgreSQL and mutation cases as listed in the R1 assessment.

**Owner choices inside R1:** O-a, what to record for a superseded token sent without a valid proof (recommended: nothing, or a counter; not an audit row, which attackers could then write); O-b, whether a valid-proof reuse within a short grace period, or with a proof older than the rotation, should revoke (see §6.4); a dated note on ADR-0010's alarm wording.

### 6.4 New: a lost refresh response turns an honest client into a "token thief"

If identity commits a rotation and the response is lost (timeout, dropped connection), the app keeps the old token: its comment says "a transient failure … keeps the stored session: the refresh token was not spent" (`IdentityAuthenticator.kt`, class KDoc), **which is wrong in this case**. The next refresh presents a superseded token with a **valid** proof: identity revokes the session and raises a reuse alarm. The user is signed out. A network attacker able to drop responses can provoke it. The A2 review's I-2 (a revoke-all delayed past its deadline arriving after a later refresh) is the same class.

- **Not fixed by R1's reorder** (the proof is valid). Options: O-b on the server (accept the immediately previous token once, within a short window, when the proof is from the session's key: RFC 9700 permits relaxing rotation-based detection for sender-constrained tokens); or idempotent refresh (identity returns the same new tokens for a retried rotation within a short window).
- **Owner decision.** The comment should be corrected with whichever fix is chosen (it is in authentication code; not edited here).

## 7. N1: web erasure's lock order

**Finding (verified by analysis).** Web erasure deletes its challenge row **before** taking the account lock; app erasure takes the account lock and then deletes the subscriber's challenge rows. A concurrent web and app deletion of one account, or two web confirms with different codes, can deadlock. PostgreSQL aborts one transaction whole: **no inconsistency, no false success**; the loser answers 500 (and a web retry says "invalid code" although the account was erased). The comment at `pgstore/erasure.go:29-32` ("…take it first, so they queue instead of deadlocking") is untrue for web erasure.

**Reachability.** **Not at M1:** web deletion is unwired (no sender, no budget; every request answers 503; a test fails if production wires it). It needs O13 (the web deletion decision), E2, E10 and a budget: an M2 item.

**Remediation (when O13 is enabled).** Take the account lock first in `EraseSubscriberByDeletionCode`; optionally retry both erasure transactions on a deadlock and answer 503 instead of 500; correct the three comments; real-PostgreSQL tests (lock order, deterministic deadlock regression, racing app and web erasure, two codes for one account). **Recommendation:** keep it deferred, and make the fix a **gating item for enabling O13**; the comment correction could land earlier (it is identity code: OD-12 applies to its merge).

## 8. O17 and account recovery

- **O17:** [ADR-0038](../adr/0038-session-bound-access-token-revocation.md) (**Proposed**): a `sid` claim checked by edge-api against identity's session state through the database connection it already uses for replay protection, a positive-only cache of about 5 seconds, fail closed. Owner decisions D-1 to D-4 there. Recommended deadline: before M2, or before edge-api serves personal data.
- **Account recovery:** [`ACCOUNT-RECOVERY-PROPOSAL-M2.md`](ACCOUNT-RECOVERY-PROPOSAL-M2.md): requirements, five options, and a proposal (Google's own recovery plus passkeys; recovery codes only with notice and a cooling-off period; not phone, support or email for M2), with a deletion path for unreachable accounts. Owner decisions AR-1 to AR-5 there.

## 9. Readiness for the OD-12 independent human review

**What the reviewer gets**
- The branches (§2) and their PR packages (titles, bodies, evidence), held outside the repository by Claude Code for the owner.
- The governing records: ADR-0035, ADR-0036 (+ implementation note), `AUTH-DECISIONS-2026-11-13.md`, `ANDROID-IDENTITY-DECISIONS-2026-11-14.md`.
- This report, the outstanding-decisions report, the F1 proposal, the threat analysis, ADR-0038 (Proposed), the recovery proposal.
- Test evidence: Android 659+ unit tests passing, lint without findings in A2–A5 files, the APK and permission gates, mutation checks; AI reviews and their fixes per phase.

**What the reviewer does not get yet (honest gaps)**
- **No CI run of A2–A5** (they were never pushed): the live contract tests (logout, revoke-all, Google-off) have never run.
- **No device evidence:** S1–S10 all Not run; nothing has touched a real Google account.
- **AI reviews only** so far; none is the human review.

**Suggested review focus, in order:** (1) `IdentityAuthenticator` sign-out and revoke-all (the lock, the retry deadline, what is cleared when); (2) the bounded wait in `IdentityClient` (enqueue and cancel); (3) Google sign-in: the nonce from the same key, the token never resent, Credential Manager mapping, nothing activated without a client id; (4) Settings sign-out in an app-wide scope; (5) F1, R1 and §6.4 as accepted-or-not risks for M1.

**Before merge:** owner approval to push; CI green on each exact head; the review; the owner's merge approval per branch, in stack order.

## 10. Owner decisions still open (consolidated)

| # | Decision | Where |
|---|---|---|
| 1 | Google "G" mark on the button | outstanding-decisions §1 |
| 2 | The new copy as a batch, including the refusal line (§4.1: R-A recommended) | outstanding-decisions §2; this §4.1 |
| 3 | Offline sign-out line (§4.2: O-A recommended) | this §4.2 |
| 4 | O17: accept for M1, and ADR-0038 (D-1 to D-4) before M2 | ADR-0038 |
| 5 | F1: accept A + B + E (with the legacy-record rule, the `InvalidInput` split, the clock hint copy, the URL hardening classification) | §5 |
| 6 | R1: proof-first refresh and deletion, with O-a and the ADR-0010 note | §6 |
| 7 | The lost-response reuse (§6.4): O-b grace period or idempotent refresh, or accept for M1 | §6.4 |
| 8 | N1: keep deferred and gate O13 on the fix; whether the comment fix lands earlier | §7 |
| 9 | Account recovery AR-1 to AR-5, before M2 | recovery proposal |
| 10 | A2 decision 3's UI handling (continue with the existing session) | outstanding-decisions §5 |
| 11 | Arranging the OD-12 independent human review; then push, CI, merges | §9 |
| 12 | External setup in the approved order (D2 → Google Cloud/OAuth → B3/staging → Play), each approved separately | decision record Q7 |

None of these is decided by this report, and nothing in the code changes until the owner decides.
