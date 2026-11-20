package pgshared

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Session status (ADR-0038; the owner's direction of 2026-11-20): what
// edge-api reads to refuse an access token whose session was revoked, within
// seconds rather than at the token's expiry.
//
// identity_session_status is a view created by identity's migration 0014
// (SessionStatusViewDDL is that migration's statement, pinned by a test in
// pgstore). Like the replay table, this package never applies DDL; another
// service calls CheckSessionStatusSchema to refuse to start without it.

// SessionStatusViewDDL is the view exactly as identity's migration 0014
// creates it. It is not applied by this package; it exists so tests can build
// the view and so a test can prove the migration still says the same.
const SessionStatusViewDDL = `CREATE VIEW identity_session_status AS
    SELECT session_id, subscriber_id, device_key_thumbprint, is_revoked, expires_at
    FROM identity_sessions;`

// ErrSessionStatusSchemaMissing is a reachable database without the session
// status view (or without access to it): identity's migrations have not been
// applied, or the role lacks SELECT on the view.
var ErrSessionStatusSchemaMissing = errors.New("postgres: the identity_session_status view is not available (run identity's `service migrate`, and grant this role SELECT on it)")

// SessionStatusTimeout bounds one status read: a primary-key lookup on a view
// over identity_sessions.
const SessionStatusTimeout = 2 * time.Second

// CheckSessionStatusSchema verifies, without changing anything, that the view
// exists with the columns SessionStatusStore reads and that this role can read
// it.
func CheckSessionStatusSchema(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `SELECT session_id, subscriber_id, device_key_thumbprint, is_revoked, expires_at
		FROM identity_session_status LIMIT 0`)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return fmt.Errorf("%w (SQLSTATE %s)", ErrSessionStatusSchemaMissing, pg.Code)
		}
		return Redact(fmt.Errorf("postgres: checking the session status view: %w", err))
	}
	return nil
}

// SessionStatus is one session as edge-api may see it.
type SessionStatus struct {
	// Subject is the session's subscriber id: the sub of every token issued
	// from it.
	Subject string
	// DeviceKeyThumbprint is the key the session is bound to ("" if none).
	DeviceKeyThumbprint string
	Revoked             bool
	ExpiresAt           time.Time
}

// SessionStatusStore reads identity_session_status.
type SessionStatusStore struct{ pool *pgxpool.Pool }

// NewSessionStatusStore returns a store on pool, which must already be
// migrated.
func NewSessionStatusStore(pool *pgxpool.Pool) *SessionStatusStore {
	return &SessionStatusStore{pool: pool}
}

// SessionStatus reads one session: its status and true, or false when there
// is no such session. Any database error is returned (redacted), and the
// caller must fail closed. It runs under SessionStatusTimeout at most.
func (s *SessionStatusStore) SessionStatus(ctx context.Context, sessionID string) (SessionStatus, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, SessionStatusTimeout)
	defer cancel()
	var st SessionStatus
	err := s.pool.QueryRow(ctx, `
		SELECT subscriber_id, device_key_thumbprint, is_revoked, expires_at
		FROM identity_session_status WHERE session_id = $1`, sessionID).
		Scan(&st.Subject, &st.DeviceKeyThumbprint, &st.Revoked, &st.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionStatus{}, false, nil
	}
	if err != nil {
		return SessionStatus{}, false, fmt.Errorf("postgres: reading the session status: %w", Redact(err))
	}
	return st, true, nil
}
