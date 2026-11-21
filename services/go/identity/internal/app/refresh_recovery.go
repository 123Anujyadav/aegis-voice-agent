package app

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Recovering from a lost refresh response (ADR-0039; the owner's direction of
// 2026-11-20: "device-key-bound, narrowly scoped idempotent refresh").
//
// A refresh rotates the refresh token. If identity commits a rotation and the
// response is lost, the phone still holds the token it started with, and its
// retry would be reuse: the session revoked and a false theft alarm. Identity
// never stored the tokens it issued, so it cannot resend them. Instead, a
// retry of the SAME operation, from the SAME key, with EXACTLY the token that
// operation started with, within the window, and with no later operation since,
// rotates the session's current token to a new one. Nothing else is recovery:
// every other presentation of a superseded token is reuse, exactly as before.

// EventRefreshRecovered records one recovery: a retried refresh operation that
// rotated the session's current token to a new one (ADR-0039). It carries the
// session id only.
const EventRefreshRecovered SecurityEventType = "identity.refresh.recovered"

// The recovery window: how long after a refresh operation started a retry of it
// can recover (ADR-0039 "Window and retention"). The session's own lifetime
// (24 hours) caps it in any case: an expired session is refused before anything
// else.
const (
	DefaultRefreshRecoveryWindow = 24 * time.Hour
	MinRefreshRecoveryWindow     = time.Minute
	MaxRefreshRecoveryWindow     = 24 * time.Hour
)

// refreshOperationDomain separates refresh-operation id hashes from every other
// value the identity HMAC key produces.
const refreshOperationDomain = "callscreen.identity.refresh-operation.v1\x00"

var (
	// ErrInvalidRefreshOperation is an operation id that is not 32 lowercase
	// hex characters.
	ErrInvalidRefreshOperation = errors.New("identity: the refresh operation id is not 32 lowercase hex characters")
	// ErrRefreshRecoveryUnavailable is a refresh with an operation id that the
	// store cannot record or read the operation for. It fails closed: never
	// treated as reuse (no false revocation from a store fault), never
	// recovered without the record.
	ErrRefreshRecoveryUnavailable = errors.New("identity: refresh operations cannot be recorded or read")
	// ErrIdentityStoreUnavailable is a store that could not answer during a
	// refresh. It is answered 503: never as a dead session (401), which would
	// sign the phone out, and never as reuse.
	ErrIdentityStoreUnavailable = errors.New("identity: the session store could not answer")
	// ErrInvalidRefreshRecoveryWindow is a window outside
	// [MinRefreshRecoveryWindow, MaxRefreshRecoveryWindow].
	ErrInvalidRefreshRecoveryWindow = errors.New("identity: the refresh recovery window must be between 1 minute and 24 hours")
)

// RefreshOperation is a session's latest refresh operation: what a retry of it
// must match to recover. Only keyed hashes are held, never an id or a token.
type RefreshOperation struct {
	SessionID string
	// OperationHash is the keyed hash of the client's operation id.
	OperationHash string
	// StartTokenHash is the hash of the refresh token the operation presented.
	StartTokenHash string
	// DeviceKeyThumbprint is the key whose proof started the operation (the
	// session's key).
	DeviceKeyThumbprint string
	// StartedAt is when the operation first rotated.
	StartedAt time.Time
	// Recovered is true once a retry of the operation has recovered. Recovery
	// is one-shot (ADR-0039 "recovers once"): a further retry of the same
	// operation is refused without revocation (refreshOperation).
	Recovered bool
}

// RefreshOperationRepository stores each session's latest refresh operation:
// one record per session, deleted with it. A repository without it cannot
// serve refreshes that carry an operation id (ErrRefreshRecoveryUnavailable).
type RefreshOperationRepository interface {
	// ReplaceSessionRecordingOperation is ReplaceSession's compare-and-swap
	// (which deletes the record when it rotates), with the session's operation
	// record then set to op, in the same transaction: both or neither. A nil op
	// is exactly ReplaceSession.
	ReplaceSessionRecordingOperation(ctx context.Context, session *UserSession, expectedRefreshTokenHash string, op *RefreshOperation) error
	// RefreshOperation returns the session's operation record, or nil and no
	// error when there is none.
	RefreshOperation(ctx context.Context, sessionID string) (*RefreshOperation, error)
}

// ValidRefreshOperationID reports whether id is an operation id: exactly 32
// lowercase hex characters (16 random bytes).
func ValidRefreshOperationID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// CheckStorableRefreshOperation is the rule every repository applies before
// storing an operation record for session: the session's own id, canonical
// keyed hashes, the session's key, and a start time.
func CheckStorableRefreshOperation(session *UserSession, op *RefreshOperation) error {
	if op == nil {
		return nil
	}
	if op.SessionID != session.SessionID || !ValidRefreshTokenHash(op.OperationHash) ||
		!ValidRefreshTokenHash(op.StartTokenHash) || op.DeviceKeyThumbprint == "" ||
		op.DeviceKeyThumbprint != session.DeviceKeyThumbprint || op.StartedAt.IsZero() {
		return ErrInvalidRefreshOperationRecord
	}
	return nil
}

// ErrInvalidRefreshOperationRecord is an operation record a repository refuses
// to store (CheckStorableRefreshOperation).
var ErrInvalidRefreshOperationRecord = errors.New("identity: the refresh operation record is not storable")

// SetRefreshRecoveryWindow sets the recovery window. Configuration, like the
// other setters: call it before serving.
func (s *IdentityService) SetRefreshRecoveryWindow(d time.Duration) error {
	if d < MinRefreshRecoveryWindow || d > MaxRefreshRecoveryWindow {
		return ErrInvalidRefreshRecoveryWindow
	}
	s.refreshRecoveryWindow = d
	return nil
}

func (s *IdentityService) recoveryWindow() time.Duration {
	if s.refreshRecoveryWindow == 0 {
		return DefaultRefreshRecoveryWindow
	}
	return s.refreshRecoveryWindow
}

// refreshOperationHash is the stored form of an operation id: HMAC-SHA-256
// under the identity key, domain-separated.
func (s *IdentityService) refreshOperationHash(id string) string {
	return HashRefreshToken(s.secretKey, refreshOperationDomain+id)
}

// recovers reports whether a retry recovers (ADR-0039 Protocol 5): the
// session's record names this operation (keyed hashes, constant time), this
// exact starting token and this key, and started within the window. The
// session is live and the proof is the session's key: the caller checked both.
// "No later operation" holds by construction: each refresh replaces or deletes
// the one record.
func (s *IdentityService) recovers(rec *RefreshOperation, operationID, presentedHash, jkt string) bool {
	if rec == nil {
		return false
	}
	sameOperation := equalHash(rec.OperationHash, s.refreshOperationHash(operationID))
	sameStart := equalHash(rec.StartTokenHash, presentedHash)
	sameKey := rec.DeviceKeyThumbprint == jkt
	inWindow := s.now().Sub(rec.StartedAt) <= s.recoveryWindow()
	return sameOperation && sameStart && sameKey && inWindow
}

// DeviceRefresh is one proof-bound refresh request.
type DeviceRefresh struct {
	SessionID    string
	RefreshToken string
	// Method is the request's HTTP method; Proof its DPoP proof.
	Method string
	Proof  string
	// IntegrityToken is the optional Play Integrity token (ADR-0031 D31.4).
	IntegrityToken string
	// OperationID is the optional refresh operation id (ADR-0039): 32
	// lowercase hex characters, the same for every retry of one refresh.
	// Empty is a refresh without recovery, exactly as before ADR-0039.
	OperationID string
}

// recordingSwap is the rotation's compare-and-swap. A refresh with an operation
// id records op through RefreshOperationRepository (refreshableSession refused
// the id if the repository has none); one without an id is plain
// ReplaceSession, which deletes any record as it rotates, so an old id can never
// recover after the phone has moved on.
//
// Losing the swap (a concurrent refresh or recovery) is ErrInvalidToken with no
// revocation. Any other failure of a refresh that carries an id is
// ErrRefreshRecoveryUnavailable.
func (s *IdentityService) recordingSwap(ctx context.Context, session *UserSession, expected string, op *RefreshOperation, hasID bool) error {
	var err error
	if ops, ok := s.repo.(RefreshOperationRepository); ok && hasID {
		err = ops.ReplaceSessionRecordingOperation(ctx, session, expected, op)
	} else {
		err = s.repo.ReplaceSession(ctx, session, expected)
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrSessionConflict):
		return ErrInvalidToken
	case hasID:
		return fmt.Errorf("%w: %w", ErrRefreshRecoveryUnavailable, err)
	case errors.Is(err, ErrRefreshTokenNotHashed), errors.Is(err, ErrInvalidIntegrityTier), errors.Is(err, ErrDeviceKeyAlreadyEnrolled):
		return err
	}
	return fmt.Errorf("%w: %w", ErrIdentityStoreUnavailable, err)
}

// refreshOperation decides what a proof-verified refresh is (ADR-0039) and
// what its swap records:
//
//   - The current token with an id: a new operation, recorded.
//   - The current token without one: nothing (the swap deletes any record).
//   - Another token without an id: refreshMismatch, as before ADR-0039.
//   - Another token with an id: a recovery of the recorded operation if it
//     matches (recovers) and has not recovered before; the record is kept,
//     marked Recovered. A matching retry of an operation that already
//     recovered is ErrInvalidToken WITHOUT revocation or alarm: it proved the
//     session's key, the operation and its starting token, so it is the
//     phone's own duplicate, not theft evidence, but recovery is one-shot
//     (ADR-0039; independent review M1). Anything else is refreshMismatch.
//
// The result is recovering for a recovery, and the error is refreshMismatch's
// answer, ErrInvalidToken, or ErrRefreshRecoveryUnavailable.
func (s *IdentityService) refreshOperation(ctx context.Context, session *UserSession, operationID, presentedHash, jkt string) (op *RefreshOperation, recovering bool, err error) {
	current := equalHash(session.RefreshTokenHash, presentedHash)
	switch {
	case current && operationID == "":
		return nil, false, nil //nolint:nilnil // nothing to record is not an error
	case current:
		return &RefreshOperation{
			SessionID: session.SessionID, OperationHash: s.refreshOperationHash(operationID),
			StartTokenHash: presentedHash, DeviceKeyThumbprint: jkt, StartedAt: s.now(),
		}, false, nil
	case operationID == "":
		return nil, false, s.refreshMismatch(ctx, session.SessionID, presentedHash)
	}
	rec, err := s.refreshRecovery(ctx, session.SessionID, operationID, presentedHash, jkt)
	if err != nil {
		return nil, false, err
	}
	if rec == nil {
		return nil, false, s.refreshMismatch(ctx, session.SessionID, presentedHash)
	}
	if rec.Recovered {
		return nil, false, ErrInvalidToken
	}
	used := *rec
	used.Recovered = true
	return &used, true, nil
}

// refreshRecovery answers a refresh whose (proof-verified) token is not the
// session's current one and that carries an operation id: the operation it
// recovers, or nil when it is not a recovery (the caller then treats it as
// any mismatch). A store that cannot answer is ErrRefreshRecoveryUnavailable.
func (s *IdentityService) refreshRecovery(ctx context.Context, sessionID, operationID, presentedHash, jkt string) (*RefreshOperation, error) {
	ops, ok := s.repo.(RefreshOperationRepository)
	if !ok {
		return nil, ErrRefreshRecoveryUnavailable
	}
	rec, err := ops.RefreshOperation(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefreshRecoveryUnavailable, err)
	}
	if !s.recovers(rec, operationID, presentedHash, jkt) {
		return nil, nil
	}
	return rec, nil
}
