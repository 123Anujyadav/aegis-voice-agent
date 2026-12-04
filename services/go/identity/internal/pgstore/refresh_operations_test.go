package pgstore

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/services/go/identity/internal/app"
)

// Lost-refresh-response recovery against PostgreSQL (ADR-0039, migration
// 0013): two service replicas sharing one database. Real-database tests, gated
// like the rest of this package's.

const recoveryOp = "0123456789abcdef0123456789abcdef"

type recoveryReplicas struct {
	a, b    *app.IdentityService
	device  *ecdsa.PrivateKey
	sess    *app.UserSession
	clock   time.Time
	counter atomic.Int64
}

func newRecoveryReplicas(t *testing.T, env *pgEnv) *recoveryReplicas {
	t.Helper()
	clock := time.Now().Truncate(time.Second)
	now := func() time.Time { return clock }
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a, b := replica(t, env.poolA, key, now), replica(t, env.poolB, key, now)
	device, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	req, err := a.RequestOtp(ctx, replicaMSISDN)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := a.ValidateOtpWithDeviceProof(ctx, req, replicaCode, "POST", replicaProof(t, device, "e1", replicaEnrolURL, clock))
	if err != nil {
		t.Fatalf("enrol: %v", err)
	}
	return &recoveryReplicas{a: a, b: b, device: device, sess: sess, clock: clock}
}

func (r *recoveryReplicas) refresh(t *testing.T, svc *app.IdentityService, token, op string) (string, error) {
	t.Helper()
	_, refresh, err := svc.RefreshDevice(ctx, app.DeviceRefresh{
		SessionID: r.sess.SessionID, RefreshToken: token, Method: "POST", OperationID: op,
		Proof: replicaProof(t, r.device, fmt.Sprintf("op-%d", r.counter.Add(1)), replicaRefreshURL, r.clock),
	})
	return refresh, err
}

func operationRows(t *testing.T, env *pgEnv, sessionID string) int {
	t.Helper()
	var n int
	if err := env.poolB.QueryRow(ctx, `SELECT count(*) FROM identity_refresh_operations WHERE session_id = $1`, sessionID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A refresh on replica A whose response is lost is recovered on replica B with
// new tokens; the row holds keyed hashes only; the recovered session is live;
// a refresh without an id deletes the row; the old operation is then reuse.
func TestRefreshRecovery_Postgres_LostResponseRecoversOnAnotherReplica(t *testing.T) {
	env := requirePostgres(t)
	r := newRecoveryReplicas(t, env)
	t0 := r.sess.RefreshToken
	lost, err := r.refresh(t, r.a, t0, recoveryOp)
	if err != nil {
		t.Fatalf("refresh on A: %v", err)
	}
	var row string
	if qerr := env.poolB.QueryRow(ctx, `SELECT row_to_json(o)::text FROM identity_refresh_operations o WHERE session_id = $1`,
		r.sess.SessionID).Scan(&row); qerr != nil {
		t.Fatalf("the operation was not recorded: %v", qerr)
	}
	for _, secret := range []string{recoveryOp, t0, lost} {
		if strings.Contains(row, secret) {
			t.Fatal("the operation row holds a raw id or token")
		}
	}
	got, err := r.refresh(t, r.b, t0, recoveryOp)
	if err != nil {
		t.Fatalf("retry on B: %v, want recovery", err)
	}
	if got == lost || got == t0 {
		t.Fatal("recovery returned an earlier token")
	}
	var recovered bool
	if qerr := env.poolB.QueryRow(ctx, `SELECT recovered FROM identity_refresh_operations WHERE session_id = $1`,
		r.sess.SessionID).Scan(&recovered); qerr != nil || !recovered {
		t.Fatalf("recovered flag = (%v, %v), want true", recovered, qerr)
	}
	if _, derr := r.refresh(t, r.a, t0, recoveryOp); !errors.Is(derr, app.ErrInvalidToken) || errors.Is(derr, app.ErrTokenReused) {
		t.Fatalf("a second recovery: err = %v, want ErrInvalidToken without reuse", derr)
	}
	next, err := r.refresh(t, r.a, got, "")
	if err != nil {
		t.Fatalf("refresh with the recovered token: %v", err)
	}
	if n := operationRows(t, env, r.sess.SessionID); n != 0 {
		t.Fatalf("a refresh without an id left %d operation rows", n)
	}
	if _, err := r.refresh(t, r.b, t0, recoveryOp); !errors.Is(err, app.ErrTokenReused) {
		t.Fatalf("old operation after the phone moved on: err = %v, want reuse", err)
	}
	if _, err := r.refresh(t, r.a, next, ""); !errors.Is(err, app.ErrInvalidToken) {
		t.Fatalf("the session survived reuse: err = %v", err)
	}
}

// Concurrent retries of one lost operation on two replicas: exactly one
// recovers (one-shot); the others are refused; none revokes.
func TestRefreshRecovery_Postgres_ConcurrentRetriesNeverRevoke(t *testing.T) {
	env := requirePostgres(t)
	r := newRecoveryReplicas(t, env)
	t0 := r.sess.RefreshToken
	if _, err := r.refresh(t, r.a, t0, recoveryOp); err != nil {
		t.Fatal(err)
	}
	const n = 6
	proofs := make([]string, n)
	for i := range proofs {
		proofs[i] = replicaProof(t, r.device, fmt.Sprintf("conc-%d", i), replicaRefreshURL, r.clock)
	}
	var ok, lostSwap atomic.Int32
	errs := make([]error, n)
	race(n, func(i int) {
		svc := r.a
		if i%2 == 1 {
			svc = r.b
		}
		_, _, err := svc.RefreshDevice(ctx, app.DeviceRefresh{
			SessionID: r.sess.SessionID, RefreshToken: t0, Method: "POST", Proof: proofs[i], OperationID: recoveryOp,
		})
		switch {
		case err == nil:
			ok.Add(1)
		case errors.Is(err, app.ErrInvalidToken):
			lostSwap.Add(1)
		default:
			errs[i] = err
		}
	})
	for i, err := range errs {
		if err != nil {
			t.Errorf("retry %d: %v", i, err)
		}
	}
	if ok.Load() != 1 || ok.Load()+lostSwap.Load() != n {
		t.Fatalf("ok=%d lost=%d of %d", ok.Load(), lostSwap.Load(), n)
	}
	var revoked bool
	if err := env.poolB.QueryRow(ctx, `SELECT is_revoked FROM identity_sessions WHERE session_id = $1`, r.sess.SessionID).Scan(&revoked); err != nil || revoked {
		t.Fatalf("revoked = (%v, %v)", revoked, err)
	}
}

// The row goes with its session (ON DELETE CASCADE), and the CHECKs refuse a
// raw value.
func TestRefreshRecovery_Postgres_RowIsBoundedAndHashed(t *testing.T) {
	env := requirePostgres(t)
	r := newRecoveryReplicas(t, env)
	if _, err := r.refresh(t, r.a, r.sess.RefreshToken, recoveryOp); err != nil {
		t.Fatal(err)
	}
	if _, err := env.poolA.Exec(ctx, `UPDATE identity_refresh_operations SET operation_hash = $1`, recoveryOp); err == nil {
		t.Error("a raw operation id was stored")
	}
	if _, err := env.poolA.Exec(ctx, `UPDATE identity_refresh_operations SET start_token_hash = 'rt_1'`); err == nil {
		t.Error("a non-canonical start token hash was stored")
	}
	if _, err := env.poolA.Exec(ctx, `DELETE FROM identity_sessions WHERE session_id = $1`, r.sess.SessionID); err != nil {
		t.Fatal(err)
	}
	if n := operationRows(t, env, r.sess.SessionID); n != 0 {
		t.Fatalf("%d operation rows outlived their session", n)
	}
}
