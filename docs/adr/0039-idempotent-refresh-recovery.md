# ADR-0039: Recovering from a lost refresh response (device-key-bound, narrowly scoped)

- **Status:** **Accepted (direction) by the owner, 2026-11-20:** "device-key-bound, narrowly scoped idempotent refresh"; "Bind recovery to the same device key and the relevant refresh operation. Prevent arbitrary replay, cross-device recovery and token disclosure. Preserve refresh-token rotation and theft detection." Not "a broad grace period that accepts arbitrary previous tokens". **The protocol below is Claude Code's proposed implementation detail** under that direction. Being implemented locally; not merged. High-risk: the **OD-12 independent human review is outstanding** and required before merge.
- **Date:** 2026-11-20
- **Deciders:** the repository owner (see `README.md`, "Approval")
- **Independent human review:** required (rule 8b). Not started.
- **Related:** ADR-0010 §5–§6 (rotation and reuse detection), ADR-0029 (token profile), [`M1-SECURITY-CLOSURE-2026-11-20.md`](../phase19/M1-SECURITY-CLOSURE-2026-11-20.md) §6.4, R1 (proof-first refresh: a prerequisite).

---

## Context

- Every refresh **rotates** the refresh token: identity stores only HMAC hashes (`identity_sessions.refresh_token_hash`; a canonical-hash CHECK and `CheckStorableSession` forbid raw tokens) and records each replaced hash in `identity_refresh_tokens_superseded` (migration 0007). Presenting a superseded token is **reuse**: the session is revoked and `identity.refresh.token_reused` raises ADR-0010's theft alarm.
- If identity commits a rotation and **the response is lost** (a timeout, a dropped connection), the phone still holds the old token. Its next refresh is reuse: an honest user is signed out and a false theft alarm is raised. A network attacker who can drop responses can provoke it. A2's review found a related case (a revoke-all delayed past its deadline).
- Identity **cannot resend** the lost tokens: it never stored them. Any recovery must **issue new tokens**.

## Decision (proposed implementation detail under the approved direction)

### Protocol

1. **Operation id (client).** Before a refresh, the app creates a **refresh operation id**: 16 random bytes as 32 lowercase hex characters, and stores it **with the session record before sending**. It keeps using that id, and the refresh token it started with, for every retry of the same refresh until one succeeds; then the record's new tokens replace both, and the next refresh gets a new id. A definitive refusal (the session ended) clears it with the session.
2. **Request.** `POST /v1/token/refresh` gains an **optional** body field `"operationId"` (`^[0-9a-f]{32}$`). Without it, refresh behaves exactly as today (no recovery). The proof is unchanged (a fresh DPoP proof per attempt, from the session's key).
3. **Proof first (R1).** The proof and the session's key are checked **before** anything about the token. A refused proof changes nothing.
4. **Normal refresh** (the presented token is current): rotate as today. If an operation id was sent, identity records the operation for the session (one record per session, replaced by each new operation): the HMAC of the id under identity's token-hash key, the **hash of the token presented**, the proof key's thumbprint, and when it started.
5. **Recovery** (the presented token is **not** current). Identity recovers **only if all** hold:
   - an operation id was sent, and the session's operation record has **the same id** (constant-time comparison of keyed hashes);
   - the presented token is **exactly the token that operation started with** (its hash equals the record's);
   - the proof's key is **the session's key**, and the record's (no cross-device recovery);
   - the operation started **within the recovery window** (below), and the session is live (not revoked, not expired);
   - **no later operation** has replaced the record (each new operation id replaces it, so once the phone has refreshed with the delivered tokens, the old token and old id are plain reuse again).

   Then identity **rotates the current token to a new one** (compare-and-swap, recording the replaced hash as superseded, exactly like a refresh), issues a new access token, returns both, and audits `identity.refresh.recovered` (a new event type: one per recovery, no personal data). **No earlier token is ever returned or re-validated.**
6. **Everything else is reuse, as today:** a superseded token with a valid proof but no id, a different id, a different starting token, an expired window, or an operation since replaced → the session is revoked and `identity.refresh.token_reused` is audited (once). A token the session never held → 401, no revocation.

### Window and retention

- **Recovery window:** default **24 hours, capped at the session's own lifetime** (a session ends 24 hours after sign-in), configurable down to 1 minute (`CS_IDENTITY_REFRESH_RECOVERY_WINDOW`). Rationale: a lost response often coincides with losing connectivity, and the app may not refresh again for an hour or more; a short window would turn exactly those cases back into false theft alarms. The binding (key, id, exact token, latest operation) is what makes recovery narrow; the window bounds retention.
- **Retention:** one operation record per session, replaced by each operation, deleted with the session (`ON DELETE CASCADE`: housekeeping and erasure already delete sessions).
- **Storage:** new table `identity_refresh_operations` (migration `0013`): `session_id` (primary key, references `identity_sessions` on delete cascade), `operation_hash`, `start_token_hash`, `device_key_thumbprint`, `started_at`. Hash columns carry the canonical 64-hex CHECK; no raw token or id is stored.

### Concurrency and failure

- The rotation and the operation record are written **in one transaction** with the session row locked (`FOR UPDATE`), as `ReplaceSession` does today; a recovery is the same compare-and-swap on the current token, so two concurrent retries cannot both rotate from the same current token: the loser gets 401 **without** revocation (as a losing concurrent refresh does today).
- If identity cannot read or write the operation record, it **fails closed for recovery** (503), never treating the request as reuse (no false revocation from a store fault) and never recovering without the record.
- A store fault on the reuse lookup is no longer treated as reuse (R1).

### Client behaviour (Android)

- The stored session gains `refreshOperationId` (nullable, default absent, so old records still decode). It is created and persisted **before** the first attempt of a refresh, kept across process restarts while the refresh is unresolved, and cleared with the new tokens or with the session.
- A network failure, a timeout or a 5xx **keeps** the session, the token and the id (as today, now correctly: the next attempt recovers if the server had rotated).

## Security analysis

| Threat | Outcome |
|---|---|
| Stolen old refresh token, **no device key** | Proof refused first: nothing happens (R1) |
| Stolen old refresh token **and** operation id, no key | Same: proof refused |
| Another device's key | Refused: the key must be the session's and the record's |
| Replaying the recovery later | Once the phone refreshes with new tokens, a new operation replaces the record: the old token is reuse → revoked and alarmed |
| Two recoveries racing | Compare-and-swap: one rotates; the other gets 401 without revocation |
| An attacker **with** the device key (malware on the phone) | Can recover, as it can already refresh: out of scope for any rotation scheme |
| Token disclosure | None: recovery issues new tokens; old ones are never returned |
| Theft detection | Kept for every presentation outside the narrow conditions |

## Consequences

- **Positive:** a lost response no longer signs the user out or raises a false theft alarm; rotation and reuse detection are unchanged otherwise.
- **Negative:** one table and one write per refresh that carries an id; a new audit event type and metric label; a body field (optional, so older apps are unaffected).

## Tests (required)

Unit (memory repository) and real-PostgreSQL, plus HTTP: a lost response then a retry with the same id recovers once; a retry without the id, with another id, with another starting token, after the window, or after a later operation is reuse (revoked, one alarm); another key is refused without revocation; concurrent retries: exactly one rotation, no revocation; the operation record is cascaded away with the session; a store failure on the record answers 503 without revocation; old clients (no id) behave exactly as before. Android: the id is persisted before sending, survives a restart, is reused on retry, and is cleared on success and on sign-out.

## As implemented locally (2026-11-20; not merged, not deployed)

Backend on the local branch `feat/m1-sec-backend` (commit `1c7be19`); Android on `feat/m1-sec-android`. Implementation details beyond the protocol above:

- **Recording:** a refresh with an id goes through `ReplaceSessionRecordingOperation` (the compare-and-swap and the record in one transaction). **Every rotation through `ReplaceSession` deletes the record** in the same transaction, so a refresh without an id (an old client, or a bug that drops the id) also ends the operation: "no later operation" holds by construction.
- **Recovery is one-shot** (independent review M1, commit `075be9c`): the record is kept, marked `recovered`. A further retry of the same operation is refused (`401`) without revocation or alarm, since it proved the key, the operation and its starting token. So a lost *recovery* response ends the session on that phone (the user signs in again); nothing is revoked. The next refresh with the delivered tokens replaces or deletes the record.
- **Residual risk (documented):** a duplicate of the original request delayed in the network past the client's timeout can still recover after the phone has used another answer, leaving the phone with a superseded token (its next refresh is then reuse). The app never has two requests of one operation in flight; this needs a delayed duplicate from the network path.
- **The id's hash** is HMAC-SHA-256 under the identity key with its own domain (`callscreen.identity.refresh-operation.v1`).
- **Configuration:** `CS_IDENTITY_REFRESH_RECOVERY_WINDOW` (a Go duration, 1m to 24h; unset is 24h; anything else refuses startup).
- **Errors:** a malformed id is `400 ERR_INVALID_INPUT` before the proof is spent; a store that cannot read or write the record is `503 ERR_TEMPORARILY_UNAVAILABLE`, nothing rotated or revoked; a repository without operation records refuses an id the same way.
- **Concurrency:** concurrent retries of one operation never revoke; exactly one recovers, and the others lose the swap or find the operation recovered (`401`, nothing revoked).
- **Store faults:** a session store that cannot answer during refresh is `503` (never `401`, which would sign the phone out).
- **Android:** the id is stored before sending and kept until new tokens are stored. If a server without ADR-0039 refuses the field (`ERR_MALFORMED_BODY`), the refresh is retried once without it (independent review H1). A pending operation is settled before deletion, logout and revoke-all; if it cannot be settled, those requests are not sent (the stored token may be superseded), logout signs the phone out unconfirmed, and revoke-all and deletion report a failure.
- **Deployment order:** deploy the backend before, or together with, an app that sends `operationId`. The fallback above keeps an older server usable, but without recovery.
- **Audit and metric:** `identity.refresh.recovered` (session id only), counted in `identity_security_events_total{type}`.

## Approval record

| Item | Value |
|---|---|
| Owner decision | **2026-11-20:** the direction ("device-key-bound, narrowly scoped idempotent refresh"); recorded in `ANDROID-IDENTITY-DECISIONS-2026-11-14.md` §5 |
| Proposed details needing confirmation | The 24-hour default window; the new audit event type |
| Independent human review | **Outstanding** (OD-12); required before merge |
