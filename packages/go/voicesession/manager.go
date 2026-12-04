package voicesession

import (
	"context"
	"errors"
	"fmt"
	"sync"

	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// The live sessions of one process (VA-10b; docs/voice/SESSION-SERVICE-DESIGN.md)
// ---------------------------------------------------------------------------
//
// Host-agnostic: whatever process ends up hosting calls (ADR-0041, Proposed)
// needs exactly this bookkeeping, and nothing here decides where that is. A
// Manager guarantees:
//
//   - exactly one session per call: a second Start for a call that is live is
//     refused, so a reconnecting media stream cannot open a second actor;
//   - a bound on live sessions (voice.Config.MaxSessions in a service);
//   - every session's resources released when its call ends, however it ends:
//     Run returns only after the pipeline has drained (hang-up, cancellation,
//     failure) and the slot is freed then;
//   - an orderly shutdown: no new calls, live calls given until the deadline
//     to end on their own, then cancelled, and every Run joined.

// Manager errors.
var (
	ErrDuplicateCall = errors.New("voicesession: the call already has a live session")
	ErrAtCapacity    = errors.New("voicesession: the process is at its session limit")
	ErrManagerClosed = errors.New("voicesession: the process is shutting down")
)

// Manager holds a process's live sessions, one per call.
type Manager struct {
	max    int
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	live   map[voice.CallID]struct{}
	closed bool
	wg     sync.WaitGroup
}

// NewManager returns a Manager allowing at most maxSessions live calls.
func NewManager(maxSessions int) (*Manager, error) {
	if maxSessions <= 0 {
		return nil, fmt.Errorf("voicesession: maxSessions must be positive, got %d", maxSessions)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{max: maxSessions, ctx: ctx, cancel: cancel, live: make(map[voice.CallID]struct{})}, nil
}

// Start builds and runs the session for one call. When set, onEnd receives
// the call's summary (codes and counts only) once the session has fully ended
// and its slot is free.
func (m *Manager) Start(cfg Config, onEnd func(Summary)) (*Session, error) {
	call := cfg.Pipeline.Call
	if call == "" {
		return nil, errors.New("voicesession: a session needs its call's id")
	}
	m.mu.Lock()
	switch {
	case m.closed:
		m.mu.Unlock()
		return nil, ErrManagerClosed
	case hasCall(m.live, call):
		m.mu.Unlock()
		return nil, ErrDuplicateCall
	case len(m.live) >= m.max:
		m.mu.Unlock()
		return nil, ErrAtCapacity
	}
	m.live[call] = struct{}{} // reserved before New, so a racing Start is refused
	m.wg.Add(1)
	m.mu.Unlock()

	s, err := New(cfg)
	if err != nil {
		m.free(call)
		m.wg.Done()
		return nil, err
	}
	go func() {
		// Done last: Shutdown returns only after every onEnd has run, so a
		// host's logging or export is never torn down under it (VA-10 review
		// M2). The slot is freed first, so the call id may start again.
		defer m.wg.Done()
		summary, _ := s.Run(m.ctx) //nolint:errcheck // Run errs only on a second Run, which this never does
		m.free(call)
		if onEnd != nil {
			onEnd(summary)
		}
	}()
	return s, nil
}

func hasCall(live map[voice.CallID]struct{}, call voice.CallID) bool {
	_, ok := live[call]
	return ok
}

// free releases a call's slot.
func (m *Manager) free(call voice.CallID) {
	m.mu.Lock()
	delete(m.live, call)
	m.mu.Unlock()
}

// Active returns how many calls are live.
func (m *Manager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.live)
}

// Shutdown refuses new calls, lets live calls end on their own until ctx is
// done, then cancels the rest (each ends as cancelled, its pipeline drained)
// and waits for every session to have ended. It returns ctx's error when calls
// had to be cancelled.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()

	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		m.cancel()
		return nil
	case <-ctx.Done():
		m.cancel()
		<-done // each session's own drain is bounded (endingDrainLimit)
		return ctx.Err()
	}
}
