# ADR-0040: Account recovery and the deletion of unreachable accounts (M2)

- **Status:** **Accepted (direction) by the owner, 2026-11-20:** "Google's recovery and passkeys", recovery codes only with documented safeguards, and a deletion path for accounts nobody can reach. **Not implemented, and not to be activated:** "Do not activate recovery services or change production account flows yet." The architecture below is **Claude Code's proposed implementation detail** under that direction; parts marked "owner" need the owner before they are built. High-risk (account security, privacy): an implementing ADR amendment or change, and the **OD-12 independent human review**, come before any code.
- **Date:** 2026-11-20
- **Deciders:** the repository owner (see `README.md`, "Approval")
- **Independent human review:** required before implementation (rule 8b). Not started.
- **Consulted:** none
- **Informed:** —
- **Related:** ADR-0035 D35.5 (passkeys), D35.7 (recovery at M1: none), D35.10 (erasure; web deletion for Google-only accounts at M2); ADR-0037 (WebAuthn library, Proposed until the passkey phase); ADR-0038 (session-bound tokens); [`ACCOUNT-RECOVERY-PROPOSAL-M2.md`](../phase19/ACCOUNT-RECOVERY-PROPOSAL-M2.md) (requirements R-S1…R-U2 and the options compared).

---

## Context

At M1 an account whose every sign-in method is lost is lost, and cannot be deleted by its owner (D35.7). Most "cannot sign in" cases are a new phone or a forgotten Google password, which **Google's own account recovery** already solves for the Google method. What remains: a Google account that is gone for good, and the right to erasure (DPDP) for accounts nobody can reach.

## Decision (direction approved; details proposed)

1. **Recovery of the Google method is Google's.** Lily AI builds nothing for it and holds no Google credential (unchanged, ADR-0035).
2. **A second method: passkeys** (D35.5, via ADR-0037 when accepted). An account with both methods survives the loss of either. Onboarding and Settings encourage adding a passkey once passkeys exist. *(Proposed detail: copy and placement are owner/UX decisions.)*
3. **Recovery codes: allowed only with these safeguards** (all of them; none optional):
   - **S-1 Strength:** at least 10 codes of at least 80 bits each, shown once, stored by identity only as keyed hashes under a dedicated key (never a raw code).
   - **S-2 Proof of device:** a code is accepted only together with a DPoP proof from a new device key, which becomes the new session's key (ADR-0010 binding unchanged).
   - **S-3 Rate limits:** per account and per source, at least as strict as sign-in's; failures counted and alarmed.
   - **S-4 Notice and cooling-off:** using a code notifies every device still signed in and starts a cooling-off period (owner: its length) during which a signed-in device can cancel the recovery; sensitive actions wait for it to end.
   - **S-5 Clean break:** a completed recovery revokes every earlier session (revoke-all) and spends the code; a new set can be generated only from a signed-in session.
   - **S-6 Audit:** every step is an audit event without personal data or codes.
   - **Owner:** whether codes are offered at all in M2, and the cooling-off length. Without S-4 in place, codes are **not** offered.
4. **Not used for recovery in M2:** a phone number (SIM swap and recycling; needs the phone-verification ADR), support-led recovery (social engineering), email (withdrawn direction; ADR-0035 never links by email).
5. **Deleting an account nobody can reach:**
   - **Web deletion with Google Sign-In** (D35.10): proving the account by signing in with Google on the web deletion page, then the same erasure code path as in-app deletion. **N1 must be fixed first** (`ACCOUNT-DELETION.md` §3.5).
   - **An operator erasure tool** for accounts with no working method: an audited, two-person, run-once tool over the same erasure code path (no second implementation), used only after the owner's defined proof of ownership (owner: what proof).
6. **Unchanged:** device keys and DPoP binding, revoke-all, the M1 tester allowlist and account-creation cap until the owner lifts them.

## Consequences

- **Positive:** no new route weaker than signing in; erasure always possible; the common cases need nothing from Lily AI.
- **Negative:** passkeys must ship before recovery improves; recovery codes, if chosen, add records, rate limits, a notification path and UX; the operator tool needs process and training.
- **Risks kept:** a person who loses Google and has no passkey and no codes still loses the account (as at M1), but can now have it erased.

## What is built when (none of it now)

| Step | Needs |
|---|---|
| Passkeys | ADR-0037 accepted, the RP domain (B3), `assetlinks.json` (X1) |
| Recovery codes (if chosen) | The owner's choice and cooling-off length; a notification channel to signed-in devices (FCM or in-app check: an owner/provider decision) |
| Web deletion with Google | E10 (the page and domain), N1 fixed, OD-12 |
| Operator erasure tool | The owner's proof-of-ownership rule; two-person procedure |

## Approval record

| Item | Value |
|---|---|
| Owner decision | **2026-11-20:** direction approved ("Google's recovery and passkeys"; codes only with safeguards; deletion path); not to be activated yet. Recorded in `ANDROID-IDENTITY-DECISIONS-2026-11-14.md` §5 |
| Independent human review | **Outstanding** (OD-12); required before implementation |
| Other approvals | Each external piece (domain, notification provider) separately |
