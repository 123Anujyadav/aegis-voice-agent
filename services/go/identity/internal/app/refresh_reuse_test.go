package app

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/dpop"
)

// Reuse detection needs a token the session actually held (RFC 9700
// §4.14.2); a token it never held is refused and revokes nothing
// (docs/phase19/REFRESH-TOKEN-THREAT-ANALYSIS.md §3).

// Through real rotations, with no test hook: the superseded token, presented
// again WITH THE SESSION'S OWN KEY, is reuse and revokes the session (R1: theft
// detection is kept for authenticated reuse).
func TestRefreshReuse_ARealSupersededTokenRevokes(t *testing.T) {
	ctx := context.Background()
	r, k, sess := newRefreshRig(ctx, t)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	old := sess.RefreshToken
	if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", r.refreshProof(t, k, "r1")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", r.refreshProof(t, k, "r2")); !errors.Is(err, ErrTokenReused) {
		t.Fatalf("err = %v, want ErrTokenReused", err)
	}
	if stored, _ := r.repo.GetSession(ctx, sess.SessionID); !stored.IsRevoked {
		t.Fatal("reuse of a superseded token did not revoke")
	}
	if len(reuseEvents(aud)) != 1 {
		t.Fatalf("reuse events = %d, want 1", len(reuseEvents(aud)))
	}
}

// A token the session never held revokes nothing and is not audited as reuse,
// and the holder of the current token refreshes normally. Since R1 the proof
// is verified first, so each guess spends its own proof.
func TestRefreshReuse_ATokenNeverHeldRevokesNothing(t *testing.T) {
	ctx := context.Background()
	r, k, sess := newRefreshRig(ctx, t)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	for i, guess := range []string{"rt_guessed", sess.SessionID, ""} {
		p := r.refreshProof(t, k, "guess"+string(rune('a'+i)))
		if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, guess, "POST", p); !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrTokenReused) {
			t.Fatalf("guess %q: err = %v, want ErrInvalidToken", guess, err)
		}
	}
	r.assertUnrotated(ctx, t, sess.SessionID, sess.RefreshToken)
	if len(reuseEvents(aud)) != 0 {
		t.Fatal("a guess was audited as reuse")
	}
	if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, sess.RefreshToken, "POST", r.refreshProof(t, k, "r1")); err != nil {
		t.Fatalf("the current token, after the guesses: %v", err)
	}
}

// R1 (owner decision of 2026-11-20): a superseded token sent WITHOUT a valid
// proof from the session's key (none, garbage, another key, the wrong URL)
// revokes nothing and raises no reuse alarm; the session's own device keeps
// refreshing. Only authenticated reuse is theft evidence.
func TestRefreshReuse_ASupersededTokenWithoutTheKeysProofRevokesNothing(t *testing.T) {
	ctx := context.Background()
	r, k, sess := newRefreshRig(ctx, t)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	old := sess.RefreshToken
	_, current, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", r.refreshProof(t, k, "r1"))
	if err != nil {
		t.Fatal(err)
	}
	other := deviceKey(t)
	for name, proof := range map[string]string{
		"none":      "",
		"garbage":   "garbage",
		"other key": r.refreshProof(t, other, "o1"),
	} {
		if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", proof); !errors.Is(err, ErrInvalidDeviceProof) || errors.Is(err, ErrTokenReused) {
			t.Fatalf("%s: err = %v, want ErrInvalidDeviceProof without reuse", name, err)
		}
	}
	if stored, _ := r.repo.GetSession(ctx, sess.SessionID); stored.IsRevoked {
		t.Fatal("a superseded token without the key's proof revoked the session")
	}
	if len(reuseEvents(aud)) != 0 {
		t.Fatalf("reuse events = %d, want 0", len(reuseEvents(aud)))
	}
	if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, current, "POST", r.refreshProof(t, k, "r2")); err != nil {
		t.Fatalf("the device's current token no longer refreshes: %v", err)
	}
}

// Concurrent authenticated presentations of one superseded token revoke the
// session once and raise the alarm once (RevokeSessionOnce).
func TestRefreshReuse_ConcurrentReuseAuditsOnce(t *testing.T) {
	ctx := context.Background()
	r, k, sess := newRefreshRig(ctx, t)
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	old := sess.RefreshToken
	if _, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", r.refreshProof(t, k, "r1")); err != nil {
		t.Fatal(err)
	}
	proofs := make([]string, 8)
	for i := range proofs {
		proofs[i] = r.refreshProof(t, k, "c"+string(rune('a'+i)))
	}
	var wg sync.WaitGroup
	for _, p := range proofs {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			_, _, _ = r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, old, "POST", p)
		}(p)
	}
	wg.Wait()
	if stored, _ := r.repo.GetSession(ctx, sess.SessionID); !stored.IsRevoked {
		t.Fatal("reuse did not revoke")
	}
	if n := len(reuseEvents(aud)); n != 1 {
		t.Fatalf("reuse events = %d, want exactly 1", n)
	}
}

// supersededFailingRepo cannot answer the superseded-token lookup.
type supersededFailingRepo struct{ *MemoryIdentityRepository }

func (supersededFailingRepo) SupersededRefreshToken(context.Context, string, string) (bool, error) {
	return false, errors.New("store down")
}

// If the store cannot say whether the token was held, the store's error is
// returned and nothing is revoked or audited (R1): a store fault is not theft
// evidence, and treating it as reuse let a never-held token raise the alarm.
func TestRefreshReuse_AnUnanswerableLookupRevokesNothing(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryIdentityRepository()
	r := newEnrollRig(t, supersededFailingRepo{m}, m, dpop.NewMemoryReplayStore()).withRefresh(t, dpop.NewMemoryReplayStore())
	aud := &recordingSecurityAuditor{}
	r.svc.SetSecurityAuditor(aud)
	k := deviceKey(t)
	sess := r.enrolKey(ctx, t, "req_a", k)
	_, _, err := r.svc.RefreshTokenWithDeviceProof(ctx, sess.SessionID, "rt_unknown", "POST", r.refreshProof(t, k, "r1"))
	if err == nil || errors.Is(err, ErrTokenReused) || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("err = %v, want the store's error, neither reuse nor ErrInvalidToken", err)
	}
	if stored, _ := m.GetSession(ctx, sess.SessionID); stored.IsRevoked {
		t.Fatal("an unanswerable lookup revoked the session")
	}
	if len(reuseEvents(aud)) != 0 {
		t.Fatal("an unanswerable lookup was audited as reuse")
	}
}

// Two refreshes of one token race: the loser is refused without revoking (it
// was not theft), and its token, now superseded by the winner's swap, is reuse
// if presented again.
func TestRefreshReuse_ARaceLoserIsNotRevokedButItsTokenIsSuperseded(t *testing.T) {
	ctx := context.Background()
	svc := withFixedOtp(NewIdentityService(NewMemoryIdentityRepository(), testRefreshKey))
	sess := validatedSession(ctx, t, svc)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = svc.RefreshToken(ctx, sess.SessionID, sess.RefreshToken)
		}(i)
	}
	wg.Wait()
	wins, reused := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrTokenReused):
			// A late racer that read after the swap sees the superseded token:
			// that is reuse, and revoking is correct.
			reused++
		case !errors.Is(err, ErrInvalidToken):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d refreshes won, want exactly 1", wins)
	}
	// Presented again after the race, the token is reuse. If a late racer
	// already detected that, the session is revoked and the answer is the
	// revoked session's ErrInvalidToken.
	_, _, err := svc.RefreshToken(ctx, sess.SessionID, sess.RefreshToken)
	if reused == 0 && !errors.Is(err, ErrTokenReused) {
		t.Fatalf("the superseded token presented after the race: err = %v, want ErrTokenReused", err)
	}
	if reused > 0 && !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("after a detected reuse: err = %v, want the revoked session's ErrInvalidToken", err)
	}
}
