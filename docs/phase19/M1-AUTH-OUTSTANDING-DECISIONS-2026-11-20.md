# M1 Google sign-in and sign-out: decisions the owner still has to make

- **As of:** 2026-11-20. Android A2–A5 are committed on local branches (`feat/a2-…` to `feat/a5-auth-docs`, head `4ae91b8` and later), **not pushed, not merged, not reviewed under OD-12**. Nothing external exists.
- **Prepared by:** Claude Code, for the owner. **Nothing here changes behaviour**: no authentication or session semantics were changed to prepare it, and none will be without the owner's decision.
- **Facts used** (verified in the code on 2026-11-20):
  - access tokens live **15 minutes** (`packages/go/accesstoken`, `Lifetime`), and verifiers allow **60 seconds** of clock skew (`DefaultClockSkew`);
  - every access token is **bound to the device's key** (`cnf.jkt`): edge-api accepts it only with a DPoP proof signed by that phone's non-exportable Android Keystore key;
  - edge-api has **one protected route today**, `GET /v1/me` (the account id and the device thumbprint);
  - a session ends **24 hours after sign-in** whatever happens (`account_sessions.go`), and refresh tokens are single-use and also DPoP-bound;
  - the device key is **kept** on sign-out (Android identity plan Q3) and destroyed only after a confirmed deletion.

## 1. The Google "G" mark on the sign-in button

- **Today:** the button is the app's own primary button with the words **"Continue with Google"**, and no Google mark. No Google asset is in the repository.
- **Why it is the owner's:** it is branding, and Google's mark is Google's.
- **Not verified here:** Google publishes branding rules for its sign-in buttons (the "Sign in with Google" branding guidelines). Whether a words-only button complies has **not** been checked in this session.
- **Options:**
  - **A. Google's official button assets and styles** (with the "G" mark), used as Google's guidelines say. Needs: downloading Google's assets (an external asset under Google's terms), a design pass, and an APK-size check.
  - **B. Keep the words-only button**, if the guidelines allow it.
  - **C. No app button:** let Credential Manager's own sheet offer Google (a different option type, `GetGoogleIdOption`, possibly shown automatically). Changes the onboarding flow and A02g.
- **Recommendation:** **B for internal testing (M1)**, after someone reads Google's current guidelines; **A before any public release** if the guidelines require it. A is low engineering cost once the owner approves the asset.

## 2. The wording of the new screens

Written by Claude Code under the 2026-11-20 working authorization; **none of it has been reviewed by the owner.** Translators have not started (worksheets carry the English only).

| Where | Words |
|---|---|
| Sign-in step (A02g) | "Sign in to Lily AI" · "Use your Google account to sign in." · **Continue with Google** · "Signing in…" |
| Sign-in messages | "Sign-in is not available in this build." · "There is no Google account on this phone. Add one in your phone's settings, then try again." · "Google sign-in is not available on this phone right now. Check that Google Play services is up to date." · "This Google account cannot sign in yet." (every refusal; decision 5) · "No connection. Check your network and try again." · "Sign-in is not available right now. Try again in a moment." · "Your sign-in could not be saved on this device. Try again." · "Something went wrong. Try again." |
| SIM screen button | "Continue" (was "Verify Phone Number") |
| Settings (A51) | **Sign out** · "Sign out?" / "You will need to sign in again to use your Lily AI account on this phone." · "Signing out…" · **Sign out of all devices** · "Sign out of all devices?" / "Every phone signed in to your Lily AI account is signed out, this one included. Other phones lose access within about 15 minutes." / **Sign out everywhere** · "Signing out of all devices…" · "No connection, so we could not confirm that your other devices were signed out. This phone is still signed in. Check your network and try again." · "We could not confirm that your other devices were signed out. This phone is still signed in. Try again later." |
| Signed-out notice (A73) | "You signed out of all devices." (new; A2 decision 2 said to reuse "You signed out." *initially*) |
| Deletion screen | "…To delete an account, sign in to it first." (was "…sign in with its number first.") |

- **Points worth the owner's attention:**
  - "This Google account cannot sign in **yet**" suggests a refusal is temporary. It is the single message for every refusal (not on the allowlist, the hourly cap, a replayed or invalid token). Alternative: "This Google account cannot sign in to Lily AI." The cap case is genuinely temporary, the others are not.
  - The "15 minutes" sentence depends on decision 3 below.
  - No privacy statement was added to the sign-in screen on purpose: that belongs with the privacy policy and Play Data safety review (`ANDROID-DATA-INVENTORY.md` D12).
- **Recommendation:** review these as one batch before external testers see them; the strings are in one place per module, and the worksheets regenerate from them.

## 3. O17: other phones keep access for up to about 15 minutes after "Sign out of all devices"

**What happens.** Revoke-all ends every session on the server at once: each phone's **next refresh is refused**, and the phone then shows the signed-out notice at its next session check (at most hourly, when the app is open). But an **access token already issued** carries no session id, and edge-api does not consult sessions, so it stays valid until it expires: **up to 15 minutes, plus up to 60 seconds of clock skew**.

**Real implications today.**
- The token is **bound to the other phone's Keystore key**: a copied token is useless anywhere else. Using it needs that phone, or code running on it.
- What it opens today is **`GET /v1/me` only**: the account id and the device's key thumbprint. No call data, contacts or settings are served by edge-api yet.
- So the window is small in effect **now**, and grows with every protected route M2 adds.

**Attack scenarios.**
1. **Lost or stolen, unlocked phone:** the owner signs out everywhere from another phone. For up to ~16 minutes the thief's copy of the app can still call edge-api with the current token; then it is locked out for good (refresh refused). Today: they can read the account id.
2. **Malware on a phone:** it can use the phone's key to sign proofs, so it can use the token until expiry, and in principle refresh before the revoke-all lands. After revoke-all it has at most ~16 minutes. (Malware with code execution on the phone is a larger problem than this window.)
3. **A shared phone, previous user:** if they signed out everywhere, the phone's app keeps a token for up to ~16 minutes, but no screen offers its data beyond the account id today.

**Mitigations.**

| Option | What it does | Cost | Effect |
|---|---|---|---|
| **A. Accept for M1** | Nothing; the copy already says "within about 15 minutes" | None | Window stays; acceptable while edge-api serves only `/v1/me` and users are allowlisted testers |
| **B. Shorter access tokens** (e.g. 5 minutes) | Change ADR-0010's lifetime | Small code change; ~3× refresh traffic; ADR change | Window ≤ ~6 minutes; not immediate |
| **C. Session-bound tokens** | Add the session id to access tokens; edge-api checks revocation (a lookup or a short cache, or a revocation feed) | A design (new ADR), edge-api ↔ identity coupling, latency, an outage mode to decide | Effectively immediate revocation |
| **D. A short revocation list** | Identity publishes revoked sessions; edge-api caches them briefly | Similar to C, simpler data | Near-immediate |

**Recommendation:** **A for M1** (if the owner chooses it, it becomes a recorded risk the owner has accepted; **it is not accepted today**); then **C (or D) before M2 or before edge-api serves any personal data**, whichever comes first, under a new ADR. B is an acceptable interim if C slips. The A51 spec's own line ("a revocation that takes effect in fifteen minutes is not a security control") stays true until then; the copy does not claim otherwise.

## 4. An offline sign-out leaves the server session alive, without saying so

**What happens.** "Sign out" always signs this phone out (Q2): the session is removed from the phone even when identity cannot be reached (about 20 seconds of retries). The server's session then ends only at its **own expiry: 24 hours after it was signed in** (not 24 hours after the sign-out). The signed-out notice says "You signed out." whether or not the server confirmed (`SignOutOutcome.SignedOut(serverConfirmed = false)` is not shown).

**Real implications.**
- After an offline sign-out, the phone **no longer holds the refresh token**. The server session cannot be resumed from the phone, by its user or by anyone who picks it up later.
- To use the leftover server session someone would need **both** a copy of the refresh token taken **before** the sign-out **and** signatures from this phone's Keystore key (refresh requires a proof from the session's key; the key is kept, Q3). In practice that means code that was already running on the phone with the session open: an attacker who already had everything.
- The main harm is **expectation**: the person believes they are signed out "on the server" too, and is not told otherwise. For a shared or handed-over phone this is fine (the token is gone); for a compromised phone, sign-out was never the remedy.

**Attack scenarios.**
1. **Malware already on the phone** copies the refresh token, then the person signs out while offline. The malware can keep refreshing (it can sign with the key) until the session's 24-hour end, unless "Sign out of all devices" is used from somewhere with a connection.
2. **No realistic attack** for a phone that is merely offline, lost after signing out, or handed to someone else: the token is gone and cannot be recreated.

**Mitigations.**

| Option | What it does | Changes auth semantics? | Notes |
|---|---|---|---|
| **A. Say it on screen** | When the server did not confirm, A73 (or Settings) adds a line such as: "We could not reach Lily AI, so your sign-in ends on our side within 24 hours. To end it now, use Sign out of all devices when you are online." | **No** (display only; needs the outcome passed to the notice and new copy) | Honest; small; copy needs the owner's review |
| **B. Finish the logout later** | Keep a sealed "pending logout" (session id + refresh token) and send it when the phone is next online, then delete it | **Yes:** a token is kept after sign-out | Closes the gap for the common case; needs a design, the OD-12 review, and the owner's decision |
| **C. Shorter sessions** | Reduce the 24-hour session | **Yes** | More sign-ins for everyone; not recommended for this alone |
| **D. Accept as is** | Nothing | No | Allowed by Q2 today |

**Recommendation:** **A for M1** (the owner approves the wording; no semantics change); evaluate **B** before production together with decision 3's revocation design. Q2 itself stays as decided.

## 5. Smaller decisions noticed while validating the record

| Item | Today | Needs |
|---|---|---|
| **A2 decision 3 in the UI** | `AlreadySignedIn` on the sign-in step continues onboarding with the existing session (nothing asked of Google). Onboarding is normally reached only when signed out, so this is rare | Confirm, or ask for "sign out first" behaviour |
| **Q6's shared staging signing key** | Staging builds are signed with each machine's debug key; the plan's shared staging key does not exist | Part of the external setup (an owner-held key, then its SHA-1 in an Android OAuth client) |
| **Process death during sign-out** | A confirmed sign-out survives leaving Settings, but not the app's process being killed mid-retry (up to 20 s) | Accept (recommended), or a persisted retry (overlaps option 4B) |

## 6. Security items to resolve before production (not M1 blockers unless the owner says so)

1. **OD-12:** the independent human review of all identity changes (G1–G3 merged on internal assurance; A2–A5 unmerged). Required before M2 (rule 8b), and before merging A2–A5 under the standing rule.
2. **Decision 3 (O17)** and **decision 4 (offline logout)** above.
3. **F1:** a refused refresh proof signs the user out (proposed fix awaiting the owner, H7; [`F1-REFRESH-PROOF-REJECTION.md`](F1-REFRESH-PROOF-REJECTION.md)).
4. **R1:** refresh and deletion handle token reuse before checking the proof (recorded for a future decision; [`REFRESH-TOKEN-THREAT-ANALYSIS.md`](REFRESH-TOKEN-THREAT-ANALYSIS.md) §3.1).
5. **N1:** web-erasure lock order (deferred to O13 by the owner).
6. **Recovery:** losing every sign-in method loses the account at M1 (D35.7); due before M2.
7. **No device evidence yet** for any of S1–S10.
