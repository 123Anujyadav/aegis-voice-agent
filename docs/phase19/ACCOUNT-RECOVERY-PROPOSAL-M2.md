# Account recovery for M2: requirements and a proposal

- **Status:** **a proposal**, prepared by Claude Code on 2026-11-20 for the owner. Nothing here is decided or built. Recovery is account security and privacy: **every choice below is the owner's**, and the result is high-risk (an ADR, then the OD-12 independent human review).
- **Why now:** ADR-0035 D35.7 says that **at M1 an account whose every sign-in method is lost is lost**, and that **before M2** the owner decides a recovery position and a deletion path for accounts nobody can reach (DPDP: the right to erasure).

## 1. Where things stand (M1)

- **Sign-in methods:** Google Sign-In only (ADR-0035). Passkeys are the accepted direction, but ADR-0037 stays Proposed until the passkey phase. Phone verification is a separate, later capability; SMS sign-in is not offered.
- **Lost Google method, recoverable through Google:** most "I can't sign in" cases are a lost phone or a forgotten Google password. **Google's own account recovery** restores the Google account, and with it Lily AI (D35.7 "New phone, same person"). Lily AI holds no Google credential and needs to do nothing.
- **Lost for good:** a deleted or permanently lost Google account. Then:
  - nobody can sign in to the Lily AI account, and nobody at Lily AI can restore it;
  - it cannot be deleted by its owner (in-app deletion needs a session; web deletion for Google-only accounts is an M2 item, D35.10); **no operator erasure tool exists**;
  - a new sign-up creates a new, empty account.
- At M1 these are the owner's testers' test accounts only.

## 2. Requirements for any recovery route

**Security**
- **R-S1. Never weaker than signing in.** A recovery route that is easier to pass than Google Sign-In becomes the way in for an attacker (account takeover). Everything below is judged against that.
- **R-S2. Proof of the same person, not just of a matching detail.** An email address, a phone number or a name is not proof: ADR-0035 never links an account "by email, name or any unverified attribute" (its decision driver 2) and uses the Google email only as the M1 tester-list gate; and a phone number can be ported or SIM-swapped.
- **R-S3. Rate limits and lockouts** per account and per source, as for sign-in.
- **R-S4. Notice and a delay:** existing devices are told when recovery starts; a cooling-off period lets the real owner stop a hostile recovery; sensitive actions are held during it.
- **R-S5. Bound to a device key:** a recovered sign-in creates a new DPoP-bound session like any sign-in, and revokes the old sessions (revoke-all), so nothing from before carries over except the account.
- **R-S6. Audited:** every recovery step has an audit event (no personal data in it), and an operator-assisted step needs two people.
**Privacy**
- **R-P1. Minimal data:** no new personal data collected just for recovery unless the owner decides it (and the data inventory, privacy policy and Play Data safety say so).
- **R-P2. Erasure is always possible:** an account its owner can no longer reach must still be erasable on request (DPDP), with a defined way to establish that the requester is the account's owner.
**Usability**
- **R-U1.** The common cases (new phone, forgotten Google password) need nothing from Lily AI.
- **R-U2.** Whatever extra step exists is offered at sign-up or in Settings, not first discovered after the loss.

## 3. Options

| Option | What it is | Meets | Risks and costs |
|---|---|---|---|
| **A. A second method: passkeys** | ADR-0037's passkeys, linked to the same account (D35.5). Losing one method, the other signs in | R-S1, R-S2, R-S5; no new personal data | Needs ADR-0037 accepted, the RP domain (B3) and `assetlinks.json`; Android 9+ only; people must actually add one |
| **B. Recovery codes** | At sign-up (or in Settings), the app shows a set of one-time codes; identity stores only their hashes; a code plus a new device key signs in, then revokes the old sessions | R-S1 (if codes are long and rate-limited), R-S3, R-S5; no new personal data | People lose codes too; showing and storing them safely is UX work; a stolen code is a takeover unless R-S4's notice and delay apply |
| **C. Verified phone number** | A phone verified on the account (the later phone-verification capability) used as a recovery factor | Familiar | **Fails R-S2:** SIM swap and number recycling; needs SMS/DLT (paid, external); INV-ID-1/2 collision rules (ADR-0035) |
| **D. Support-led recovery** | A person at Lily AI checks evidence and re-links a method | Covers every case | **Social engineering** (the classic takeover route); needs operator tooling, identity proofing, two-person review, training; personal data handled by staff |
| **E. Email** | A link or code to an email address | Familiar | The email-first direction was **withdrawn** (ADR-0032); ADR-0035 never links by email, and uses the Google email only as the M1 tester-list gate |

**Deletion of unreachable accounts (R-P2)**, separately:
- **Web deletion with Google Sign-In** (D35.10's M2 item): the person proves the account by signing in with Google on the web deletion page. Covers every account whose Google login still works.
- **An operator erasure tool** for the rest: an audited, two-person, run-once tool that erases a named account after the owner's defined proof, with the same erasure code path as in-app deletion (no second implementation).

## 4. Proposal (for the owner to accept, change or reject)

1. **M2 baseline:** rely on **Google's own recovery** for the Google method (nothing to build), and offer **passkeys as the second method** (option A), encouraged in onboarding and Settings ("Add a passkey so you can still sign in if you lose access to your Google account").
2. **Recovery codes** (option B) as an **owner choice**: recommended only with R-S4's notice and cooling-off in place. Not recommended without them.
3. **Not recommended for M2:** phone-number recovery (C), until the phone-verification ADR deals with SIM swap; support-led recovery (D); email (E).
4. **Deletion path:** web deletion with Google Sign-In (D35.10) for M2, plus the operator erasure tool with a two-person rule for accounts with no working method.
5. **Unchanged in any case:** the device key, DPoP binding, revoke-all on recovery, and the M1 allowlist and account-creation cap until the owner lifts them.

## 5. Owner decisions needed

| # | Decision |
|---|---|
| **AR-1** | The recovery position for M2: Google's recovery plus passkeys (proposed), with or without recovery codes |
| **AR-2** | If recovery codes: how many, how long, when they are offered, and the cooling-off period |
| **AR-3** | The deletion path for unreachable accounts: web deletion (D35.10) and an operator erasure tool, and what proof the operator requires |
| **AR-4** | Whether support-led recovery is ever offered (proposed: no, for M2) |
| **AR-5** | The order relative to ADR-0037 (passkeys) and ADR-0038 (session-bound revocation) |

## 6. Work that follows a decision (not started)

- An ADR for the chosen recovery position (high-risk), then the OD-12 review.
- Identity: the chosen route's records (for example recovery-code hashes), rate limits, audit events, revoke-all on recovery; real-PostgreSQL tests.
- Android: Settings entries and copy; onboarding encouragement; device tests.
- Documents: the data inventory, privacy policy, Play Data safety, and the account-deletion record.
