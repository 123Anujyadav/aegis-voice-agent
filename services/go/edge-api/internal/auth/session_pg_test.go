package auth

import (
	"context"
	"net/http"
	"testing"
)

// Session-bound tokens against PostgreSQL (ADR-0038): two independent
// instances read identity_session_status through the real view.

// A revocation in the database refuses the token at every instance once the
// cache bound has passed.
func TestPostgres_RevokedSessionIsRefusedAtEveryInstance(t *testing.T) {
	env := requirePostgres(t, true)
	in := openInstances(t, env, 2)
	a, b := in.rigs[0], in.rigs[1]
	tok := a.token(t)
	for _, r := range []*rig{a, b} {
		if got := r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok))); got.code != http.StatusOK {
			t.Fatalf("live session: %d %s", got.code, got.raw)
		}
	}
	if _, err := env.admin.Exec(context.Background(), `UPDATE identity_sessions SET is_revoked = TRUE`); err != nil {
		t.Fatal(err)
	}
	a.clock.add(SessionCacheTTL) // the instances share one clock
	for i, r := range []*rig{a, b} {
		r.reached.Store(0)
		wantRefused(t, r, r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok))), http.StatusUnauthorized, "ERR_INVALID_TOKEN", "invalid_token")
		if got := in.rts[i].Authenticator().checks.Value(SessionRevoked); got != 1 {
			t.Errorf("instance %d: revoked checks = %d, want 1", i, got)
		}
	}
}

// The view becomes unreadable (an outage, a dropped grant): every request
// past the cache bound fails closed with 503, and service resumes when it is
// readable again.
func TestPostgres_SessionStatusOutageFailsClosed(t *testing.T) {
	env := requirePostgres(t, true)
	in := openInstances(t, env, 1)
	r := in.rigs[0]
	tok := r.token(t)
	if got := r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok))); got.code != http.StatusOK {
		t.Fatalf("live session: %d %s", got.code, got.raw)
	}
	ctx := context.Background()
	if _, err := env.admin.Exec(ctx, `ALTER VIEW identity_session_status RENAME TO identity_session_status_gone`); err != nil {
		t.Fatal(err)
	}
	r.clock.add(SessionCacheTTL)
	r.reached.Store(0)
	wantRefused(t, r, r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok))), http.StatusServiceUnavailable, "ERR_TEMPORARILY_UNAVAILABLE", "")
	if _, err := env.admin.Exec(ctx, `ALTER VIEW identity_session_status_gone RENAME TO identity_session_status`); err != nil {
		t.Fatal(err)
	}
	if got := r.do(t, "GET", path, auth(tok, r.goodProof(t, "GET", tok))); got.code != http.StatusOK {
		t.Fatalf("after the outage: %d %s", got.code, got.raw)
	}
}
