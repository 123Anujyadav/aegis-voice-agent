package auth

import (
	"context"
	"sync"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/pgshared"
)

// Session-bound access tokens (ADR-0038; the owner's direction of 2026-11-20:
// option 3, fail closed, a cache of about 5 seconds).
//
// Every access token names the identity session it was issued from (sid).
// After the token and its proof verify, Middleware confirms that session still
// exists, belongs to the token's subject, is bound to the token's key, and is
// neither revoked nor expired. So a logout, a revoke-all, an account deletion
// or a detected token reuse refuses the session's access tokens here within
// SessionCacheTTL, not at their expiry (up to 16 minutes later).
//
// ONLY LIVE ANSWERS ARE CACHED, per replica, for at most SessionCacheTTL and
// never past the session's own expiry. A refused answer is never cached as
// live, and refusing evicts the entry. A store that cannot answer FAILS
// CLOSED (503), as replay protection already does: there is no "allow while
// unsure".

// SessionCacheTTL bounds how long a live answer is reused: how long after a
// revocation a replica can still admit the session's access tokens.
const SessionCacheTTL = 5 * time.Second

// sessionCacheMax bounds the cache. When it is full, expired entries are
// dropped; if it is still full, it is emptied (the only cost is queries).
const sessionCacheMax = 4096

// SessionSource reads a session's status: pgshared.SessionStatusStore in
// production. It reports found false for no such session, and an error when it
// could not answer.
type SessionSource interface {
	SessionStatus(ctx context.Context, sessionID string) (status pgshared.SessionStatus, found bool, err error)
}

var _ SessionSource = (*pgshared.SessionStatusStore)(nil)

// Session-check outcomes, the closed vocabulary of MetricSessionChecks.
const (
	// SessionLive: the store says the session is live and matches.
	SessionLive = "live"
	// SessionCached: a live answer from the last SessionCacheTTL.
	SessionCached = "cached"
	// SessionRevoked: the session was revoked.
	SessionRevoked = "revoked"
	// SessionExpired: the session has expired.
	SessionExpired = "expired"
	// SessionUnknown: no such session (deleted, erased, or never issued).
	SessionUnknown = "unknown"
	// SessionMismatch: the session's account or key is not the token's.
	SessionMismatch = "mismatch"
	// SessionUnavailable: the store could not answer (503).
	SessionUnavailable = "unavailable"
)

type cachedSession struct {
	subject, jkt string
	until        time.Time
}

// sessionChecker is the check and its positive-only cache.
type sessionChecker struct {
	src SessionSource
	now func() time.Time
	ttl time.Duration

	mu   sync.Mutex
	live map[string]cachedSession
}

func newSessionChecker(src SessionSource, now func() time.Time) *sessionChecker {
	if now == nil {
		now = time.Now
	}
	return &sessionChecker{src: src, now: now, ttl: SessionCacheTTL, live: map[string]cachedSession{}}
}

// check is the session check for a verified token, as an outcome: SessionLive
// or SessionCached admit it; err is the store's, with SessionUnavailable.
func (c *sessionChecker) check(ctx context.Context, sessionID, subject, jkt string) (string, error) {
	now := c.now()
	if c.cached(now, sessionID, subject, jkt) {
		return SessionCached, nil
	}
	st, found, err := c.src.SessionStatus(ctx, sessionID)
	if err != nil {
		return SessionUnavailable, err
	}
	outcome := classify(st, found, now, subject, jkt)
	c.mu.Lock()
	defer c.mu.Unlock()
	if outcome != SessionLive {
		delete(c.live, sessionID)
		return outcome, nil
	}
	c.rememberLocked(now, sessionID, subject, jkt, st.ExpiresAt)
	return SessionLive, nil
}

// cached reports whether a live answer for exactly this session, account and
// key is still inside its bound.
func (c *sessionChecker) cached(now time.Time, sessionID, subject, jkt string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.live[sessionID]
	return ok && now.Before(e.until) && e.subject == subject && e.jkt == jkt
}

// classify is the store's answer as an outcome.
func classify(st pgshared.SessionStatus, found bool, now time.Time, subject, jkt string) string {
	switch {
	case !found:
		return SessionUnknown
	case st.Revoked:
		return SessionRevoked
	case !now.Before(st.ExpiresAt):
		return SessionExpired
	case st.Subject != subject || st.DeviceKeyThumbprint == "" || st.DeviceKeyThumbprint != jkt:
		return SessionMismatch
	}
	return SessionLive
}

// rememberLocked caches a live answer until the bound or the session's expiry,
// whichever is first. The caller holds mu.
func (c *sessionChecker) rememberLocked(now time.Time, sessionID, subject, jkt string, expiresAt time.Time) {
	until := now.Add(c.ttl)
	if expiresAt.Before(until) {
		until = expiresAt
	}
	if len(c.live) >= sessionCacheMax {
		for id, old := range c.live {
			if !now.Before(old.until) {
				delete(c.live, id)
			}
		}
		if len(c.live) >= sessionCacheMax {
			clear(c.live)
		}
	}
	c.live[sessionID] = cachedSession{subject: subject, jkt: jkt, until: until}
}

// admitted reports whether outcome lets the request through.
func admitted(outcome string) bool { return outcome == SessionLive || outcome == SessionCached }
