-- 0013: recovering from a lost refresh response (ADR-0039; the owner's
-- direction of 2026-11-20: "device-key-bound, narrowly scoped idempotent
-- refresh").
--
-- Each session's LATEST refresh operation: what a retry of it must match to
-- recover. A refresh that carries an operation id records it here, in the
-- same transaction as its rotation; any later refresh replaces or deletes the
-- row, so once the phone has moved on an old token is plain reuse again.
--
-- ONE ROW PER SESSION, replaced by each operation. recovered marks an
-- operation a retry has recovered: recovery is one-shot.
--
-- ONLY KEYED HASHES. operation_hash is HMAC-SHA-256(identity key, id) and
-- start_token_hash the refresh-token hash (0002) of the token the operation
-- presented; the CHECKs refuse anything that is not a canonical hash. No raw
-- id or token, no account id, no number.
--
-- BOUNDED BY THE SESSION. The row is deleted with its session (ON DELETE
-- CASCADE): by housekeeping after the session expires (at most 24 hours), and
-- by account erasure. It needs no housekeeping of its own.
--
-- FORWARD ONLY, like 0001-0012. It creates one table and touches no existing
-- table or row.
CREATE TABLE identity_refresh_operations (
    session_id             TEXT        PRIMARY KEY
        REFERENCES identity_sessions (session_id) ON DELETE CASCADE,
    operation_hash         TEXT        NOT NULL
        CONSTRAINT identity_refresh_operations_operation_canonical
        CHECK (operation_hash ~ '^[0-9a-f]{64}$'),
    start_token_hash       TEXT        NOT NULL
        CONSTRAINT identity_refresh_operations_start_canonical
        CHECK (start_token_hash ~ '^[0-9a-f]{64}$'),
    device_key_thumbprint  TEXT        NOT NULL CHECK (device_key_thumbprint <> ''),
    started_at             TIMESTAMPTZ NOT NULL,
    recovered              BOOLEAN     NOT NULL DEFAULT FALSE
);
