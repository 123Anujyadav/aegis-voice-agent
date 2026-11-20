package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/accesstoken"
	"github.com/callscreen/callscreen-platform/packages/go/dpop"
	"github.com/callscreen/callscreen-platform/packages/go/pgshared"
)

// Session-bound access tokens (ADR-0038): a verified token and proof are
// admitted only while the token's session is live. Revocation takes effect
// within SessionCacheTTL; a store that cannot answer fails closed.

// sessionToken issues a token from a fresh live session; it returns the token
// and the session id.
func (r *rig) sessionToken(t *testing.T, subject string) (string, string) {
	t.Helper()
	jkt, _ := accesstoken.ThumbprintP256(&r.device.PublicKey)
	sid := r.sessions.add(subject, jkt)
	tok, err := r.signer.Issue(sid, subject, []string{"subscriber"}, jkt)
	if err != nil {
		t.Fatal(err)
	}
	return tok, sid
}

// call makes one request with tok and a fresh proof.
func (r *rig) call(t *testing.T, tok string) resp {
	t.Helper()
	return r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok)))
}

func (r *rig) wantAdmitted(t *testing.T, got resp) {
	t.Helper()
	if got.code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", got.code, got.raw)
	}
}

// wantSessionRefused: 401 invalid_token, the handler not reached by this
// request.
func (r *rig) wantSessionRefused(t *testing.T, tok string) {
	t.Helper()
	r.reached.Store(0)
	wantRefused(t, r, r.call(t, tok), http.StatusUnauthorized, "ERR_INVALID_TOKEN", "invalid_token")
}

// A logout or revoke-all revokes the session: the token is refused once the
// cached live answer is older than SessionCacheTTL, and never later.
func TestSession_RevocationTakesEffectWithinTheCacheBound(t *testing.T) {
	r := newRig(t)
	tok, sid := r.sessionToken(t, "usr_test")
	r.wantAdmitted(t, r.call(t, tok))
	if r.seen.SessionID != sid {
		t.Errorf("principal sid = %q, want %q", r.seen.SessionID, sid)
	}
	r.sessions.update(sid, func(s *pgshared.SessionStatus) { s.Revoked = true })

	// Inside the bound a replica may still admit it from its cache...
	r.clock.add(SessionCacheTTL - time.Second)
	r.wantAdmitted(t, r.call(t, tok))
	// ...and at the bound it asks again and refuses.
	r.clock.add(time.Second)
	r.wantSessionRefused(t, tok)
	if got := r.a.checks.Value(SessionRevoked); got != 1 {
		t.Errorf("revoked checks = %d, want 1", got)
	}
	// A refusal is never cached as live: it stays refused.
	r.wantSessionRefused(t, tok)
}

// Every way a session can fail to admit its token is 401 invalid_token, the
// handler never runs, and each is counted under its own outcome.
func TestSession_EachRefusal(t *testing.T) {
	otherJKT := deviceJKTForTest(t)
	for name, c := range map[string]struct {
		mutate  func(f *fakeSessions, sid string)
		outcome string
	}{
		"revoked": {func(f *fakeSessions, sid string) { f.update(sid, func(s *pgshared.SessionStatus) { s.Revoked = true }) }, SessionRevoked},
		"expired": {func(f *fakeSessions, sid string) {
			f.update(sid, func(s *pgshared.SessionStatus) { s.ExpiresAt = now0 })
		}, SessionExpired},
		"deleted": {func(f *fakeSessions, sid string) { f.remove(sid) }, SessionUnknown},
		"another account": {func(f *fakeSessions, sid string) {
			f.update(sid, func(s *pgshared.SessionStatus) { s.Subject = "usr_other" })
		}, SessionMismatch},
		"another key": {func(f *fakeSessions, sid string) {
			f.update(sid, func(s *pgshared.SessionStatus) { s.DeviceKeyThumbprint = otherJKT })
		}, SessionMismatch},
		"no key": {func(f *fakeSessions, sid string) {
			f.update(sid, func(s *pgshared.SessionStatus) { s.DeviceKeyThumbprint = "" })
		}, SessionMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			tok, sid := r.sessionToken(t, "usr_test")
			c.mutate(r.sessions, sid)
			r.wantSessionRefused(t, tok)
			if got := r.a.checks.Value(c.outcome); got != 1 {
				t.Errorf("%s checks = %d, want 1", c.outcome, got)
			}
			if got := r.a.outcomes.Value(OutcomeInvalidToken); got != 1 {
				t.Errorf("invalid_token outcomes = %d, want 1", got)
			}
		})
	}

	t.Run("a session nobody issued", func(t *testing.T) {
		r := newRig(t)
		jkt, _ := accesstoken.ThumbprintP256(&r.device.PublicKey)
		tok, _ := r.signer.Issue("sess_never_issued", "usr_test", nil, jkt)
		r.wantSessionRefused(t, tok)
	})
}

// The store cannot answer: 503, nothing cached, and the next answer is used.
func TestSession_UnavailableFailsClosed(t *testing.T) {
	r := newRig(t)
	tok, _ := r.sessionToken(t, "usr_test")
	r.sessions.fail(errors.New("database down"))
	r.reached.Store(0)
	wantRefused(t, r, r.call(t, tok), http.StatusServiceUnavailable, "ERR_TEMPORARILY_UNAVAILABLE", "")
	if got := r.a.checks.Value(SessionUnavailable); got != 1 {
		t.Errorf("unavailable checks = %d, want 1", got)
	}
	r.sessions.fail(nil)
	r.wantAdmitted(t, r.call(t, tok))

	// A live answer cached before an outage still admits within the bound
	// (the bound is the owner's ~5 s); after it, the outage refuses.
	r.sessions.fail(errors.New("database down again"))
	r.wantAdmitted(t, r.call(t, tok))
	r.clock.add(SessionCacheTTL)
	r.reached.Store(0)
	wantRefused(t, r, r.call(t, tok), http.StatusServiceUnavailable, "ERR_TEMPORARILY_UNAVAILABLE", "")
}

// The cache: one store read per session per bound; never past the session's
// expiry; keyed to the token's account and key as well as its sid.
func TestSession_CacheIsBoundedAndExact(t *testing.T) {
	r := newRig(t)
	tok, sid := r.sessionToken(t, "usr_test")
	for i := 0; i < 5; i++ {
		r.wantAdmitted(t, r.call(t, tok))
	}
	if n := r.sessions.calls.Load(); n != 1 {
		t.Fatalf("store reads = %d for 5 requests inside the bound, want 1", n)
	}

	// A session expiring inside the bound is re-read at its expiry.
	r.sessions.update(sid, func(s *pgshared.SessionStatus) { s.ExpiresAt = r.clock.now().Add(SessionCacheTTL + 2*time.Second) })
	r.clock.add(SessionCacheTTL)
	r.wantAdmitted(t, r.call(t, tok)) // re-read: cached until the expiry, 2 s away
	r.clock.add(2 * time.Second)
	r.wantSessionRefused(t, tok)

	// A token naming a cached session but another account is not served from
	// the cache.
	r2 := newRig(t)
	tok2, sid2 := r2.sessionToken(t, "usr_test")
	r2.wantAdmitted(t, r2.call(t, tok2))
	jkt, _ := accesstoken.ThumbprintP256(&r2.device.PublicKey)
	forged, _ := r2.signer.Issue(sid2, "usr_other", nil, jkt)
	before := r2.sessions.calls.Load()
	r2.wantSessionRefused(t, forged)
	if r2.sessions.calls.Load() != before+1 {
		t.Error("a token for another account was answered from the cache")
	}
}

// The cache holds at most sessionCacheMax entries.
func TestSession_CacheSizeIsBounded(t *testing.T) {
	f := newFakeSessions()
	c := &clock{t: now0}
	checker := newSessionChecker(f, c.now)
	for i := 0; i < sessionCacheMax+10; i++ {
		sid := f.add("usr_test", "jkt")
		if outcome, err := checker.check(context.Background(), sid, "usr_test", "jkt"); err != nil || outcome != SessionLive {
			t.Fatalf("session %d: (%s, %v)", i, outcome, err)
		}
	}
	checker.mu.Lock()
	n := len(checker.live)
	checker.mu.Unlock()
	if n > sessionCacheMax {
		t.Fatalf("cache holds %d entries, more than %d", n, sessionCacheMax)
	}
}

// New refuses to build without a session source.
func TestSession_SourceIsRequired(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := New(validConfig(t, pub), dpop.NewMemoryReplayStore(), nil, nil, nil); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("no session source: err = %v", err)
	}
}

// deviceJKTForTest is the thumbprint of a key no rig uses.
func deviceJKTForTest(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jkt, err := accesstoken.ThumbprintP256(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return jkt
}
