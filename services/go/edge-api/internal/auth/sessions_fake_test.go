package auth

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/pgshared"
)

// fakeSessions is a SessionSource of registered sessions (ADR-0038). Tests
// register a session for each token they issue, so every existing test keeps
// its meaning; session tests revoke, expire or break it.
type fakeSessions struct {
	mu    sync.Mutex
	m     map[string]pgshared.SessionStatus
	err   error
	calls atomic.Int32
	next  atomic.Int64
}

func newFakeSessions() *fakeSessions { return &fakeSessions{m: map[string]pgshared.SessionStatus{}} }

// testSessions serves tests that build an Authenticator without a rig.
var testSessions = newFakeSessions()

// farFuture is a session expiry no test clock reaches.
var farFuture = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// session registers a live session for a token the rig issues: through
// addSession when the rig set one, else in testSessions (a rig built without
// newRig passes testSessions to New).
func (r *rig) session(subject, jkt string) string {
	if r.addSession == nil {
		return testSessions.add(subject, jkt)
	}
	return r.addSession(subject, jkt)
}

// add registers a live session of subject bound to jkt and returns its id.
func (f *fakeSessions) add(subject, jkt string) string {
	sid := fmt.Sprintf("sess_fake_%d", f.next.Add(1))
	f.set(sid, pgshared.SessionStatus{Subject: subject, DeviceKeyThumbprint: jkt, ExpiresAt: farFuture})
	return sid
}

func (f *fakeSessions) set(sid string, st pgshared.SessionStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[sid] = st
}

func (f *fakeSessions) update(sid string, mutate func(*pgshared.SessionStatus)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.m[sid]
	mutate(&st)
	f.m[sid] = st
}

func (f *fakeSessions) remove(sid string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.m, sid)
}

func (f *fakeSessions) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeSessions) SessionStatus(_ context.Context, sid string) (pgshared.SessionStatus, bool, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return pgshared.SessionStatus{}, false, f.err
	}
	st, ok := f.m[sid]
	return st, ok, nil
}
