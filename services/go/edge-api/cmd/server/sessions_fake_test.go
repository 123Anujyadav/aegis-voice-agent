package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/pgshared"
)

// fakeSessions is an auth.SessionSource of registered sessions (ADR-0038).
// Every token these tests issue is registered as a live session first, so
// they keep their meaning; PostgreSQL's view is the E2E test's.
type fakeSessions struct {
	mu   sync.Mutex
	m    map[string]pgshared.SessionStatus
	next atomic.Int64
}

var testSessions = &fakeSessions{m: map[string]pgshared.SessionStatus{}}

func (f *fakeSessions) add(subject, jkt string) string {
	sid := fmt.Sprintf("sess_main_%d", f.next.Add(1))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[sid] = pgshared.SessionStatus{Subject: subject, DeviceKeyThumbprint: jkt, ExpiresAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}
	return sid
}

func (f *fakeSessions) SessionStatus(_ context.Context, sid string) (pgshared.SessionStatus, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.m[sid]
	return st, ok, nil
}
