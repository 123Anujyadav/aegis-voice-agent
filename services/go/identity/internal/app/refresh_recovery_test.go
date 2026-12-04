package app

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/dpop"
)

// Recovering from a lost refresh response (ADR-0039). Every test that expects
// reuse checks the session was revoked and the alarm raised once; every test
// that expects a refusal checks nothing was revoked.

const (
	opA = "0123456789abcdef0123456789abcdef"
	opB = "fedcba9876543210fedcba9876543210"
)

type recoveryRig struct {
	*enrollRig
	k    *ecdsa.PrivateKey
	sess *UserSession
	aud  *recordingSecurityAuditor
	jti  atomic.Int64
}

func newRecoveryRig(t *testing.T) *recoveryRig {
	t.Helper()
	r, k, sess := newRefreshRig(context.Background(), t)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	return &recoveryRig{enrollRig: r, k: k, sess: sess, aud: aud}
}

// refresh presents token with operation id (empty: none) and a fresh proof by
// key (nil: the session's).
func (r *recoveryRig) refresh(t *testing.T, token, id string, key *ecdsa.PrivateKey) (string, error) {
	t.Helper()
	if key == nil {
		key = r.k
	}
	jti := fmt.Sprintf("rec-%d", r.jti.Add(1))
	access, refresh, err := r.svc.RefreshDevice(context.Background(), DeviceRefresh{
		SessionID: r.sess.SessionID, RefreshToken: token, Method: "POST",
		Proof: dpopProof(t, key, key, jti, "POST", refreshHTU, r.clock.now()), OperationID: id,
	})
	if err == nil && (access == "" || refresh == "") {
		t.Fatal("success without both tokens")
	}
	if err == nil {
		if _, verr := r.tokens.Verify(access); verr != nil {
			t.Fatalf("the access token does not verify: %v", verr)
		}
	}
	return refresh, err
}

func (r *recoveryRig) stored(t *testing.T) *UserSession {
	t.Helper()
	s, err := r.repo.GetSession(context.Background(), r.sess.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *recoveryRig) count(typ SecurityEventType) int { return countType(r.aud.snapshot(), typ) }

// wantReuse: err is reuse, the session is revoked, and exactly one alarm.
func (r *recoveryRig) wantReuse(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrTokenReused) {
		t.Fatalf("err = %v, want ErrTokenReused", err)
	}
	if !r.stored(t).IsRevoked {
		t.Fatal("reuse did not revoke the session")
	}
	if n := r.count(EventRefreshTokenReused); n != 1 {
		t.Fatalf("reuse alarms = %d, want 1", n)
	}
	if n := r.count(EventRefreshRecovered); n != 0 {
		t.Fatalf("recoveries = %d, want 0", n)
	}
}

// A lost response, then a retry of the same operation: NEW tokens, not the
// lost ones; audited once; no alarm. Recovery is ONE-SHOT (independent review
// M1): a further retry of the same operation is refused without revoking or
// alarming, and the session keeps the recovered token. Once the phone
// refreshes with the delivered tokens (a new operation), the old token and old
// id are plain reuse.
func TestRefreshRecovery_LostResponseThenRetryRecovers(t *testing.T) {
	r := newRecoveryRig(t)
	t0 := r.sess.RefreshToken
	lost, err := r.refresh(t, t0, opA, nil)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	got, err := r.refresh(t, t0, opA, nil)
	if err != nil {
		t.Fatalf("retry: %v, want recovery", err)
	}
	if got == lost || got == t0 {
		t.Fatal("recovery returned an earlier token")
	}
	if s := r.stored(t); s.IsRevoked || s.RefreshTokenHash != rth(got) {
		t.Fatalf("stored session: revoked=%v, holds the recovered token=%v", s.IsRevoked, s.RefreshTokenHash == rth(got))
	}
	if r.count(EventRefreshRecovered) != 1 || r.count(EventRefreshTokenReused) != 0 {
		t.Fatalf("events = %+v", r.aud.snapshot())
	}
	// A second retry of the same operation: refused, nothing changed.
	if _, err = r.refresh(t, t0, opA, nil); !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrTokenReused) {
		t.Fatalf("second recovery: err = %v, want ErrInvalidToken (one-shot)", err)
	}
	if s := r.stored(t); s.IsRevoked || s.RefreshTokenHash != rth(got) {
		t.Fatal("a refused duplicate revoked or rotated the session")
	}
	if r.count(EventRefreshRecovered) != 1 || r.count(EventRefreshTokenReused) != 0 {
		t.Fatalf("events after the duplicate = %+v", r.aud.snapshot())
	}
	// The phone moves on with a new operation.
	if _, nerr := r.refresh(t, got, opB, nil); nerr != nil {
		t.Fatalf("next refresh: %v", nerr)
	}
	_, err = r.refresh(t, t0, opA, nil)
	if !errors.Is(err, ErrTokenReused) || !r.stored(t).IsRevoked || r.count(EventRefreshTokenReused) != 1 {
		t.Fatalf("old operation after a new one: err = %v, want reuse", err)
	}
}

// Every retry outside the narrow conditions is reuse: revoked, one alarm.
func TestRefreshRecovery_AnythingElseIsReuse(t *testing.T) {
	for name, retry := range map[string]func(t *testing.T, r *recoveryRig, t0, t1 string) error{
		"no id": func(t *testing.T, r *recoveryRig, t0, _ string) error {
			_, err := r.refresh(t, t0, "", nil)
			return err
		},
		"another id": func(t *testing.T, r *recoveryRig, t0, _ string) error {
			_, err := r.refresh(t, t0, opB, nil)
			return err
		},
		"after the window": func(t *testing.T, r *recoveryRig, t0, _ string) error {
			r.clock.advance(DefaultRefreshRecoveryWindow + time.Second)
			_, err := r.refresh(t, t0, opA, nil)
			return err
		},
		"after a refresh without an id": func(t *testing.T, r *recoveryRig, t0, t1 string) error {
			if _, err := r.refresh(t, t1, "", nil); err != nil {
				t.Fatal(err)
			}
			_, err := r.refresh(t, t0, opA, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRecoveryRig(t)
			t0 := r.sess.RefreshToken
			t1, err := r.refresh(t, t0, opA, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.wantReuse(t, retry(t, r, t0, t1))
		})
	}

	t.Run("another starting token", func(t *testing.T) {
		r := newRecoveryRig(t)
		t0 := r.sess.RefreshToken
		t1, err := r.refresh(t, t0, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, rerr := r.refresh(t, t1, opA, nil); rerr != nil {
			t.Fatal(rerr)
		}
		// t0 was superseded earlier; opA started from t1.
		_, err = r.refresh(t, t0, opA, nil)
		r.wantReuse(t, err)
	})
}

// The window boundary, and a configured window.
func TestRefreshRecovery_Window(t *testing.T) {
	r := newRecoveryRig(t)
	t0 := r.sess.RefreshToken
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(DefaultRefreshRecoveryWindow - time.Second)
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatalf("inside the window: %v", err)
	}

	r = newRecoveryRig(t)
	if err := r.svc.SetRefreshRecoveryWindow(time.Minute); err != nil {
		t.Fatal(err)
	}
	t0 = r.sess.RefreshToken
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(time.Minute + time.Second)
	_, err := r.refresh(t, t0, opA, nil)
	r.wantReuse(t, err)

	for _, d := range []time.Duration{0, -time.Minute, time.Minute - time.Nanosecond, 24*time.Hour + time.Nanosecond} {
		if err := r.svc.SetRefreshRecoveryWindow(d); !errors.Is(err, ErrInvalidRefreshRecoveryWindow) {
			t.Errorf("window %s: err = %v", d, err)
		}
	}
}

// Another key is refused BEFORE any recovery or reuse logic (R1): nothing is
// revoked, nothing recovered, and the record still serves the real phone.
func TestRefreshRecovery_AnotherKeyIsRefusedWithoutRevocation(t *testing.T) {
	r := newRecoveryRig(t)
	t0 := r.sess.RefreshToken
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatal(err)
	}
	other := deviceKey(t)
	_, err := r.refresh(t, t0, opA, other)
	if !errors.Is(err, ErrInvalidDeviceProof) || !errors.Is(err, dpop.ErrKeyMismatch) {
		t.Fatalf("other key: err = %v", err)
	}
	if r.stored(t).IsRevoked || r.count(EventRefreshTokenReused) != 0 || r.count(EventRefreshRecovered) != 0 {
		t.Fatalf("another key changed something: events %+v", r.aud.snapshot())
	}
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatalf("the phone's own retry: %v", err)
	}
}

// Concurrent retries of one lost operation: exactly one recovers (one-shot);
// the others lose the swap or find the operation recovered (ErrInvalidToken),
// and nothing is revoked.
func TestRefreshRecovery_ConcurrentRetriesRotateOnce(t *testing.T) {
	r := newRecoveryRig(t)
	t0 := r.sess.RefreshToken
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatal(err)
	}
	const n = 8
	proofs := make([]string, n)
	for i := range proofs {
		proofs[i] = dpopProof(t, r.k, r.k, fmt.Sprintf("conc-%d", i), "POST", refreshHTU, r.clock.now())
	}
	var wg sync.WaitGroup
	var ok, lost atomic.Int32
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := r.svc.RefreshDevice(context.Background(), DeviceRefresh{
				SessionID: r.sess.SessionID, RefreshToken: t0, Method: "POST", Proof: proofs[i], OperationID: opA,
			})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrInvalidToken):
				lost.Add(1)
			default:
				t.Errorf("retry %d: %v", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok.Load() != 1 || ok.Load()+lost.Load() != n {
		t.Fatalf("ok=%d lost=%d of %d", ok.Load(), lost.Load(), n)
	}
	if r.stored(t).IsRevoked || r.count(EventRefreshTokenReused) != 0 || r.count(EventRefreshRecovered) != 1 {
		t.Fatalf("revoked=%v events=%+v", r.stored(t).IsRevoked, r.aud.snapshot())
	}
}

// opsFaultRepo makes the operation record unreadable or unwritable.
type opsFaultRepo struct {
	*MemoryIdentityRepository
	readErr, writeErr error
}

func (f *opsFaultRepo) RefreshOperation(ctx context.Context, id string) (*RefreshOperation, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return f.MemoryIdentityRepository.RefreshOperation(ctx, id)
}

func (f *opsFaultRepo) ReplaceSessionRecordingOperation(ctx context.Context, s *UserSession, expected string, op *RefreshOperation) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	return f.MemoryIdentityRepository.ReplaceSessionRecordingOperation(ctx, s, expected, op)
}

// noOpsRepo hides RefreshOperationRepository.
type noOpsRepo struct{ IdentityRepository }

func newFaultRig(t *testing.T, repo IdentityRepository, mem *MemoryIdentityRepository) *recoveryRig {
	t.Helper()
	r := newEnrollRig(t, repo, mem, dpop.NewMemoryReplayStore()).withRefresh(t, dpop.NewMemoryReplayStore())
	k := deviceKey(t)
	sess := r.enrolKey(context.Background(), t, "req_a", k)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	return &recoveryRig{enrollRig: r, k: k, sess: sess, aud: aud}
}

// A store that cannot read or write the record fails closed: 503-class
// ErrRefreshRecoveryUnavailable, nothing rotated, nothing revoked, no alarm.
// A repository without operation records refuses an id up front.
func TestRefreshRecovery_StoreFaultsFailClosed(t *testing.T) {
	storeDown := errors.New("store down")

	mem := NewMemoryIdentityRepository()
	f := &opsFaultRepo{MemoryIdentityRepository: mem}
	r := newFaultRig(t, f, mem)
	t0 := r.sess.RefreshToken
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatal(err)
	}
	current := r.stored(t).RefreshTokenHash
	f.readErr = storeDown
	if _, err := r.refresh(t, t0, opA, nil); !errors.Is(err, ErrRefreshRecoveryUnavailable) || !errors.Is(err, storeDown) {
		t.Fatalf("unreadable record: err = %v", err)
	}
	if s := r.stored(t); s.IsRevoked || s.RefreshTokenHash != current || len(r.aud.snapshot()) != 0 {
		t.Fatalf("a read fault changed something: revoked=%v events=%+v", s.IsRevoked, r.aud.snapshot())
	}
	f.readErr = nil
	f.writeErr = storeDown
	if _, err := r.refresh(t, t0, opA, nil); !errors.Is(err, ErrRefreshRecoveryUnavailable) {
		t.Fatalf("unwritable record: err = %v", err)
	}
	if s := r.stored(t); s.IsRevoked || s.RefreshTokenHash != current {
		t.Fatal("a write fault rotated or revoked")
	}
	f.writeErr = nil
	if _, err := r.refresh(t, t0, opA, nil); err != nil {
		t.Fatalf("after the fault: %v, want recovery", err)
	}

	plain := NewMemoryIdentityRepository()
	p := newFaultRig(t, noOpsRepo{plain}, plain)
	if _, err := p.refresh(t, p.sess.RefreshToken, opA, nil); !errors.Is(err, ErrRefreshRecoveryUnavailable) {
		t.Fatalf("no operation store: err = %v", err)
	}
	if _, err := p.refresh(t, p.sess.RefreshToken, "", nil); err != nil {
		t.Fatalf("no operation store, no id: %v", err)
	}
}

// A malformed id is refused before the proof is spent or anything is read;
// old clients (no id) refresh exactly as before; and the record holds keyed
// hashes only.
func TestRefreshRecovery_InputAndRecord(t *testing.T) {
	r := newRecoveryRig(t)
	t0 := r.sess.RefreshToken
	proof := r.refreshProof(t, r.k, "spent?")
	for _, bad := range []string{"0123", opA + "0", "0123456789ABCDEF0123456789ABCDEF", "g123456789abcdef0123456789abcdef"} {
		_, _, err := r.svc.RefreshDevice(context.Background(), DeviceRefresh{
			SessionID: r.sess.SessionID, RefreshToken: t0, Method: "POST", Proof: proof, OperationID: bad,
		})
		if !errors.Is(err, ErrInvalidRefreshOperation) {
			t.Fatalf("id %q: err = %v", bad, err)
		}
	}
	_, cur, err := r.svc.RefreshDevice(context.Background(), DeviceRefresh{
		SessionID: r.sess.SessionID, RefreshToken: t0, Method: "POST", Proof: proof, OperationID: opA,
	})
	if err != nil {
		t.Fatalf("the proof was spent by a malformed id: %v", err)
	}
	rec, err := r.repo.RefreshOperation(context.Background(), r.sess.SessionID)
	if err != nil || rec == nil {
		t.Fatalf("record: (%v, %v)", rec, err)
	}
	if rec.OperationHash == opA || !ValidRefreshTokenHash(rec.OperationHash) || rec.StartTokenHash != rth(t0) ||
		rec.DeviceKeyThumbprint != r.stored(t).DeviceKeyThumbprint || !rec.StartedAt.Equal(r.clock.now()) {
		t.Fatalf("record = %+v", rec)
	}
	// An old client: no id, rotation as before, and the record is gone.
	next, err := r.refresh(t, cur, "", nil)
	if err != nil {
		t.Fatalf("refresh without an id: %v", err)
	}
	if rec, err := r.repo.RefreshOperation(context.Background(), r.sess.SessionID); err != nil || rec != nil {
		t.Fatalf("a refresh without an id left the record: (%+v, %v)", rec, err)
	}
	if r.stored(t).RefreshTokenHash != rth(next) || len(r.aud.snapshot()) != 0 {
		t.Fatalf("events = %+v", r.aud.snapshot())
	}
}

// Erasure deletes the record with the session.
func TestRefreshRecovery_RecordGoesWithTheSession(t *testing.T) {
	r := newRecoveryRig(t)
	if _, err := r.refresh(t, r.sess.RefreshToken, opA, nil); err != nil {
		t.Fatal(err)
	}
	stored := r.stored(t)
	r.repo.mu.Lock()
	r.repo.eraseLocked(&SubscriberErasure{SubscriberID: stored.SubscriberID})
	r.repo.mu.Unlock()
	if rec, err := r.repo.RefreshOperation(context.Background(), r.sess.SessionID); err != nil || rec != nil {
		t.Fatalf("after erasure: (%+v, %v)", rec, err)
	}
}

// sessionFaultRepo cannot read sessions after it is armed.
type sessionFaultRepo struct {
	*MemoryIdentityRepository
	fail error
}

func (f *sessionFaultRepo) GetSession(ctx context.Context, id string) (*UserSession, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	return f.MemoryIdentityRepository.GetSession(ctx, id)
}

// Independent review M2: a session store that cannot answer is
// ErrIdentityStoreUnavailable (503), never ErrInvalidToken (401, which signs
// the phone out); an unknown session is still ErrInvalidToken.
func TestRefresh_StoreFaultIsUnavailableNotADeadSession(t *testing.T) {
	mem := NewMemoryIdentityRepository()
	f := &sessionFaultRepo{MemoryIdentityRepository: mem}
	r := newFaultRig(t, f, mem)
	f.fail = errors.New("connection reset")
	_, err := r.refresh(t, r.sess.RefreshToken, "", nil)
	if !errors.Is(err, ErrIdentityStoreUnavailable) || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("store fault: err = %v, want ErrIdentityStoreUnavailable only", err)
	}
	f.fail = ErrInvalidToken
	if _, err := r.refresh(t, r.sess.RefreshToken, "", nil); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unknown session: err = %v, want ErrInvalidToken", err)
	}
	f.fail = nil
	if _, err := r.refresh(t, r.sess.RefreshToken, "", nil); err != nil {
		t.Fatalf("after the fault: %v", err)
	}
}
