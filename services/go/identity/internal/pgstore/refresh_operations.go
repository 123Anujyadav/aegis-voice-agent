package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/callscreen/callscreen-platform/services/go/identity/internal/app"
)

// Refresh operations (app/refresh_recovery.go; ADR-0039; migration 0013).

var _ app.RefreshOperationRepository = (*Repository)(nil)

// ReplaceSessionRecordingOperation implements app.RefreshOperationRepository:
// ReplaceSession's compare-and-swap (the session row locked FOR UPDATE; a
// rotation deletes the old record) and the session's operation record set, in
// one transaction. A concurrent refresh or recovery waits for the row lock and
// then loses the swap, so at most one rotation commits from one current token,
// and the record is never changed by a swap that did not commit.
func (r *Repository) ReplaceSessionRecordingOperation(ctx context.Context, s *app.UserSession, expectedRefreshTokenHash string, op *app.RefreshOperation) error {
	if err := app.CheckStorableSession(s); err != nil {
		return err
	}
	if err := app.CheckStorableRefreshOperation(s, op); err != nil {
		return err
	}
	return inTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := replaceSessionTx(ctx, tx, s, expectedRefreshTokenHash); err != nil {
			return err
		}
		if op == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO identity_refresh_operations (session_id, operation_hash, start_token_hash, device_key_thumbprint, started_at, recovered)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (session_id) DO UPDATE SET operation_hash = EXCLUDED.operation_hash,
				start_token_hash = EXCLUDED.start_token_hash, device_key_thumbprint = EXCLUDED.device_key_thumbprint,
				started_at = EXCLUDED.started_at, recovered = EXCLUDED.recovered`,
			op.SessionID, op.OperationHash, op.StartTokenHash, op.DeviceKeyThumbprint, us(op.StartedAt), op.Recovered); err != nil {
			return fmt.Errorf("pgstore: recording the refresh operation: %w", Redact(err))
		}
		return nil
	})
}

// RefreshOperation implements app.RefreshOperationRepository: one primary-key
// lookup. No row is nil and no error.
func (r *Repository) RefreshOperation(ctx context.Context, sessionID string) (*app.RefreshOperation, error) {
	op := app.RefreshOperation{SessionID: sessionID}
	err := r.pool.QueryRow(ctx, `
		SELECT operation_hash, start_token_hash, device_key_thumbprint, started_at, recovered
		FROM identity_refresh_operations WHERE session_id = $1`, sessionID).
		Scan(&op.OperationHash, &op.StartTokenHash, &op.DeviceKeyThumbprint, &op.StartedAt, &op.Recovered)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pgstore: reading the refresh operation: %w", Redact(err))
	}
	return &op, nil
}
