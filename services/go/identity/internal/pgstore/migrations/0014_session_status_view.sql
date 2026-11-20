-- 0014: what edge-api may know about a session (ADR-0038; the owner's
-- direction of 2026-11-20: session-bound access tokens, revoked within
-- seconds).
--
-- Access tokens carry the session id (sid). edge-api, after verifying a token
-- and its DPoP proof, reads this view to confirm the session still exists,
-- belongs to the token's subject, is bound to the token's key, and is neither
-- revoked nor expired. A revocation (logout, revoke-all, deletion, reuse) then
-- takes effect at edge-api within its cache bound, not at the token's expiry.
--
-- FIVE COLUMNS, NOTHING ELSE. No refresh-token hash, no device id, no roles, no
-- integrity tier. The deployment grants edge-api's role SELECT on this view
-- only (services/go/edge-api/internal/auth/grants_test.go documents and tests
-- the grants), never on identity_sessions:
-- PostgreSQL checks the base table's privileges as the view's owner, so the
-- edge role can read these columns and nothing more.
--
-- FORWARD ONLY, like 0001-0013. It creates one view and touches no table or
-- row. pgshared.SessionStatusViewDDL is this statement, pinned by a test.
CREATE VIEW identity_session_status AS
    SELECT session_id, subscriber_id, device_key_thumbprint, is_revoked, expires_at
    FROM identity_sessions;
