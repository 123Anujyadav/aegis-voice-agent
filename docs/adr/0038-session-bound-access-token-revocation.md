# ADR-0038: Session-bound access tokens, revoked within seconds (O17)

- **Status:** **Accepted (direction) by the owner, 2026-11-20:** option 3, fail closed (D-2), a cache of about 5 seconds (D-3), before M2 (D-4); "prepare and implement session-bound access-token revocation as approved". **Being implemented locally; not merged.** The design details in "Proposed Decision Outcome" and "Implementation outline" are **Claude Code's proposed implementation details** under that direction. High-risk: the **OD-12 independent human review is outstanding** and required before merge (rule 8b).
  - **Earlier status (2026-11-20, same day):** Proposed. Not accepted, not implemented; prepared by Claude Code for the owner's decision.
- **Date:** 2026-11-20
- **Deciders:** the repository owner (see `README.md`, "Approval")
- **Independent human review:** required (rule 8b; high-risk). Not started.
- **Consulted:** none
- **Informed:** —
- **Related:** ADR-0010 (authentication and device trust: the 15-minute access token), ADR-0029 (identity's token profile: the claim set), ADR-0035 D35.9 (logout and revoke-all; its "Known limit" O17), OD-14 option B. Decision context: [`M1-AUTH-OUTSTANDING-DECISIONS-2026-11-20.md`](../phase19/M1-AUTH-OUTSTANDING-DECISIONS-2026-11-20.md) §3.

---

## Context

Facts verified in the code on 2026-11-20:

- **Access tokens** are Ed25519-signed JWTs from identity (`packages/go/accesstoken`), valid **15 minutes** (`Lifetime`), with verifiers allowing **60 seconds** of clock skew (`DefaultClockSkew`). Their claims are exactly `iss, aud, sub, iat, nbf, exp, jti, cnf, roles` (ADR-0029's profile): **no session id**.
- Every access token is **bound to the phone's key** (`cnf.jkt`). edge-api accepts it only with a fresh DPoP proof signed by that key, its `jti` reserved once in a **shared replay table in identity's PostgreSQL** (`pgshared.ReplayStore` on `identity_dpop_replay`, `services/go/edge-api/internal/auth/auth.go`). So edge-api already depends on that database, over verified TLS, for every protected request.
- **Revocation** (logout, revoke-all, deletion, reuse detection) marks sessions revoked in identity (`identity_sessions`; revoke-all records in `identity_session_revocations`, migration 0012). It stops **refresh** at once. It does **not** stop an access token already issued: edge-api never consults sessions.
- So after "Sign out of all devices" another phone keeps edge-api access for **up to 15 minutes plus 60 seconds** (O17). Today edge-api serves **one** protected route, `GET /v1/me` (the account id and the key thumbprint), so the effect is small; **every personal-data route M2 adds widens it.**
- The A51 spec says: "a revocation that takes effect in fifteen minutes is not a security control." The app's copy says "Other phones lose access within about 15 minutes."

## Decision Drivers

1. Revocation (logout, revoke-all, deletion, a detected token reuse) takes effect at edge-api **within seconds**, not minutes.
2. No new external dependency, service or credential; reuse what edge-api already trusts.
3. A bounded, measured cost per protected request (latency and database load), and replicas that agree.
4. A defined, owner-chosen behaviour when the revocation source cannot be reached (fail closed or open).
5. Rolling out without signing anyone out: tokens issued before the change keep working until they expire (at most 16 minutes).
6. No weakening of anything that exists: DPoP binding, the replay protection and the token signature stay as they are.

## Considered Options

1. **Status quo** (accept up to ~16 minutes).
2. **Shorter access tokens** (for example 5 minutes, or 2).
3. **A session id in the token, checked by edge-api against identity's session table**, with a very short cache.
4. **A revocation list** that identity writes (revoked session ids and when), which edge-api reads incrementally and holds in memory.
5. **Token introspection over HTTP** (RFC 7662): edge-api asks identity about every token.

## Proposed Decision Outcome

**Proposed: option 3** (session-bound tokens checked against identity's own session state), with the following design. **Not accepted.**

- **Token:** identity adds one claim, `sid` (the session id, which the app already holds and sends to logout), to every access token it issues. This changes ADR-0029's claim set by exactly one claim; the signature, `cnf`, lifetime and everything else stay. `packages/go/accesstoken` accepts and returns it; a token without `sid` is accepted only during the rollout window (driver 5) and refused after a configured cut-over.
- **Check:** edge-api's authenticator, **after** the existing signature, audience, lifetime, DPoP and replay checks, confirms that `sid` names a session that exists, belongs to `sub`, is bound to `cnf.jkt`, and is not revoked or expired. It reads this from identity's PostgreSQL through the connection pool it already has for replay protection, with a **read-only** query on a dedicated view (`identity_session_status`: session id, account, key thumbprint, revoked or expired) granted to edge-api's database role, so edge-api never reads tokens or anything else.
- **Cache:** a per-replica cache of **positive** answers only, for at most **N seconds** (proposed **5 s**; an owner/SRE choice). A revoked or unknown session is never cached as valid. So revocation takes effect within N seconds at every replica, and the database sees at most one status query per session per N seconds per replica.
- **When the database cannot be reached:** edge-api already answers **503** when replay protection cannot be reserved (`auth.go`), so protected requests already fail closed on that database. The session check fails the same way: **503**, never "allow". (An owner decision, D-2 below, may relax this.)
- **Refusal:** a revoked, expired, unknown or mismatched session is answered like an invalid token (`401 invalid_token`), so the app's existing handling applies: its next refresh is refused and it shows the signed-out notice.
- **Metrics and audit:** a counter of session-check outcomes (valid, revoked, unknown, mismatch, unavailable) on edge-api's existing metrics; no new personal data in logs.

### Why not the others

- **Option 1** leaves O17 open and contradicts the A51 spec; acceptable only while edge-api serves no personal data.
- **Option 2** shrinks the window but never closes it, and multiplies refresh traffic (each refresh is a DPoP-checked, database-writing request); a reasonable **interim** if option 3 slips.
- **Option 4** avoids a query per request but adds a feed, its ordering and its catch-up state, for little gain over a 5-second cache on a database edge-api already uses.
- **Option 5** adds an HTTP dependency from edge-api to identity, its latency on every request, and a new failure mode, where option 3 reuses an existing one.

### Consequences

- **Positive:** revocation effective within ~N seconds everywhere; the A51 security line becomes true; the app copy can drop "within about 15 minutes".
- **Negative:** one indexed read per session per N seconds per replica on identity's database; a schema object (the view) and a grant owned by identity's migrations; a new edge-api → identity-schema coupling (already present for replay); a claim added to the token profile (ADR-0029 amended).
- **Neutral:** DPoP binding, replay protection and signatures unchanged; tokens issued before the rollout expire within 16 minutes.

## Implementation outline (only after acceptance)

1. **Identity:** migration `0013` (the view and edge-api's grant); `sid` in issued tokens (sign-in, refresh); `accesstoken` parses and validates `sid`. Tests: the claim is present and correct; the view exposes only the five fields.
2. **edge-api:** the session check after the existing checks; the positive-only cache with its TTL as configuration (bounded, validated); 503 when unavailable; metrics. Tests: unit (each outcome, cache never holds a revoked answer, TTL bound), and real-PostgreSQL contract tests in the existing CI job: logout, then the old access token is refused within N seconds; revoke-all refuses another phone's token; deletion and reuse revocation likewise; a token without `sid` is refused after cut-over.
3. **Android:** none required (a 401 already leads to refresh and, when refused, to the signed-out notice). The Settings copy changes once this ships (owner wording).
4. **Rollout:** identity first (adds `sid`), then edge-api in "accept missing `sid`" mode, then cut-over after 16 minutes or more.

## As implemented locally (2026-11-20; not merged, not deployed)

Implemented on the local branch `feat/m1-sec-backend` (commit `d306715`), under the approved direction. Differences from the outline above, all implementation details:

- **Migration number:** the view is migration **0014** (`0014_session_status_view.sql`); 0013 went to ADR-0039's operation records.
- **No rollout window:** nothing is deployed, so no token without `sid` exists anywhere. `sid` is **required from the start** (`accesstoken.Verify` refuses a token without it); the "accept missing `sid`" mode and its cut-over were not built. If a deployment ever precedes this change, that mode must be added first.
- **`sid` format:** 1 to 128 characters of `[A-Za-z0-9_-]` (identity's ids are `sess_` + 64 hex).
- **Cache:** `SessionCacheTTL` = **5 s**, a constant (no configuration variable); live answers only, never past the session's `expires_at`; a refusal evicts; at most 4096 entries per replica (emptied when full of live entries).
- **Order:** the session is checked **after** the token, the proof and the replay reservation, so only a request that proved possession of the key costs a lookup.
- **Grants:** edge-api's role needs `SELECT` on `identity_session_status` (documented and tested in `services/go/edge-api/internal/auth/grants_test.go`, which also shows the role cannot read `identity_sessions`). Applying the grant is a deployment step for the owner/SRE.
- **Metric:** `edge_api_session_checks_total{outcome}` with `live`, `cached`, `revoked`, `expired`, `unknown`, `mismatch`, `unavailable`.
- **App copy:** the Settings line "Other phones lose access within about 15 minutes" is still true as an upper bound and was **not** changed; shortening it is an owner wording decision once this is deployed.

## Owner decisions this ADR needs

- **D-1:** accept option 3 (or choose 2 as interim, or 1 with a dated reason).
- **D-2:** when the session database cannot be reached: fail closed (proposed; consistent with replay protection today) or fail open for N seconds.
- **D-3:** the cache bound N (proposed 5 seconds) and the cut-over delay.
- **D-4:** the deadline: before M2, or before edge-api serves any personal data, whichever comes first (proposed).

## Approval record

| Item | Value |
|---|---|
| Version | — |
| Owner decision | **2026-11-20:** the recommended direction approved (option 3; D-2 fail closed; D-3 about 5 s; D-4 before M2), recorded in `ANDROID-IDENTITY-DECISIONS-2026-11-14.md` §5 |
| Independent human review | **Not started** (OD-12; required, rule 8b) |
| Other approvals | SRE: the database grant and the TTL; none needed for egress (edge-api already reaches the database) |

## References

- `packages/go/accesstoken/accesstoken.go` (claims, `Lifetime`, `DefaultClockSkew`); `services/go/edge-api/internal/auth/auth.go` (verification, shared replay store, 503 when unavailable)
- ADR-0010, ADR-0029, ADR-0035 D35.9; `docs/ux/android/07-screens-settings-premium-business.md` (A51 as built, the O17 gap)
- RFC 9449 (DPoP), RFC 7662 (token introspection), RFC 9068 (JWT access tokens)
