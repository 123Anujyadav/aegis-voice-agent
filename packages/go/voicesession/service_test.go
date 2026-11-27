package voicesession

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	media "github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// VA-10b and §4: what a service builds a call with, and the one-session-per-
// call bookkeeping a host needs — whatever host ADR-0041 settles on.
// ---------------------------------------------------------------------------

// The approved defaults, applied when the configuration leaves them zero.
func TestEffective_TheApprovedDefaults(t *testing.T) {
	t.Parallel()
	cfg, _ := newCallConfig(t, callOpts{})
	cfg.Silence = SilencePolicy{} // the service's default policy
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e := s.Effective()
	want := Effective{
		MaxUtterance: 30 * time.Second, RecognitionGrace: 2 * time.Second, TurnTimeout: cfg.Pipeline.TurnTimeout,
		PlanTimeout: 2 * time.Second, ClosureTimeout: cfg.Pipeline.TurnTimeout + 2*time.Second,
		Silence: SilencePolicy{Window: 6 * time.Second, Reprompts: 2},
		Window:  WindowLimits{MaxExchanges: 6, MaxChars: 4000, MaxCharsPerSide: 1000},
		// Code points (D5), the window's per-side limit.
		MaxTranscriptChars: 1000, MaxResponseChars: 1000,
		FaultBudget: 2,
	}
	if e != want {
		t.Errorf("effective configuration\n got %+v\nwant %+v", e, want)
	}
}

// D6: voice.Config is an outer ceiling applied after the session's defaults,
// so it only ever lowers the approved limits.
func TestEffective_TheTextCeilingOnlyLowers(t *testing.T) {
	t.Parallel()
	defaults := voice.DefaultConfig(media.PCM16Mono16k()) // 4,096 / 8,192
	low := defaults
	low.MaxTranscriptChars, low.MaxResponseChars = 500, 600
	for name, c := range map[string]struct {
		ceiling    *voice.Config
		transcript int
		response   int
	}{
		"no ceiling":                         {nil, 1000, 1000},
		"the default ceiling keeps 1,000":    {&defaults, 1000, 1000},
		"a lower ceiling lowers both limits": {&low, 500, 600},
	} {
		cfg, _ := newCallConfig(t, callOpts{ceiling: c.ceiling})
		s, err := New(cfg)
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		if e := s.Effective(); e.MaxTranscriptChars != c.transcript || e.MaxResponseChars != c.response {
			t.Errorf("%s: limits %d / %d, want %d / %d", name, e.MaxTranscriptChars, e.MaxResponseChars, c.transcript, c.response)
		}
	}
	bad := defaults
	bad.MaxTranscriptChars = 0
	cfg, _ := newCallConfig(t, callOpts{ceiling: &bad})
	if _, err := New(cfg); err == nil {
		t.Error("a ceiling of zero was accepted")
	}
}

// Unsafe settings are refused before a call starts.
func TestEffective_UnsafeSettingsAreRefused(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*Config){
		"a deadline too long":   func(c *Config) { c.Pipeline.MaxUtteranceDuration = 10 * time.Minute },
		"a deadline too short":  func(c *Config) { c.Pipeline.MaxUtteranceDuration = time.Second },
		"a grace too long":      func(c *Config) { c.Pipeline.RecognitionFinalGrace = time.Minute },
		"a negative text limit": func(c *Config) { c.Pipeline.MaxTranscriptChars = -1 },
	} {
		cfg, _ := newCallConfig(t, callOpts{})
		edit(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// ---- the Manager -----------------------------------------------------------

type ended struct {
	mu   sync.Mutex
	sums []Summary
	ch   chan Summary
}

func newEnded() *ended { return &ended{ch: make(chan Summary, 8)} }

func (e *ended) record(s Summary) {
	e.mu.Lock()
	e.sums = append(e.sums, s)
	e.mu.Unlock()
	e.ch <- s
}

func (e *ended) wait(t *testing.T) Summary {
	t.Helper()
	select {
	case s := <-e.ch:
		return s
	case <-time.After(30 * time.Second):
		t.Fatal("no session ended")
	}
	return Summary{}
}

func managedCall(t *testing.T, id string) (Config, *call) {
	t.Helper()
	return newCallConfig(t, callOpts{callID: voice.CallID(id)})
}

func TestManager_ExactlyOneSessionPerCall(t *testing.T) {
	t.Parallel()
	m, err := NewManager(4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	done := newEnded()

	first, c1 := managedCall(t, "call-a")
	if _, err := m.Start(first, done.record); err != nil {
		t.Fatalf("Start: %v", err)
	}
	again, _ := managedCall(t, "call-a")
	if _, err := m.Start(again, done.record); !errors.Is(err, ErrDuplicateCall) {
		t.Errorf("a second session for the same call: %v, want ErrDuplicateCall", err)
	}
	if n := m.Active(); n != 1 {
		t.Errorf("%d live sessions, want 1", n)
	}

	// The call ends; its slot is free, and the same call id may start again.
	c1.leg.hangUp()
	if sum := done.wait(t); sum.EndReason != EndCallEnded {
		t.Errorf("the call ended %q", sum.EndReason)
	}
	if n := m.Active(); n != 0 {
		t.Errorf("%d live sessions after the hang-up, want 0", n)
	}
	later, c2 := managedCall(t, "call-a")
	if _, err := m.Start(later, done.record); err != nil {
		t.Errorf("a new call with the ended call's id: %v", err)
	}
	c2.leg.hangUp()
	done.wait(t)
}

func TestManager_BoundsLiveSessions(t *testing.T) {
	t.Parallel()
	m, err := NewManager(2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	done := newEnded()
	var calls []*call
	for i := range 2 {
		cfg, c := managedCall(t, fmt.Sprintf("call-%d", i))
		if _, err := m.Start(cfg, done.record); err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		calls = append(calls, c)
	}
	extra, _ := managedCall(t, "call-extra")
	if _, err := m.Start(extra, done.record); !errors.Is(err, ErrAtCapacity) {
		t.Errorf("a third call: %v, want ErrAtCapacity", err)
	}
	for _, c := range calls {
		c.leg.hangUp()
		done.wait(t)
	}
	if _, err := NewManager(0); err == nil {
		t.Error("a manager of zero sessions was accepted")
	}
}

// A session that fails to build frees its reservation.
func TestManager_AFailedStartFreesItsSlot(t *testing.T) {
	t.Parallel()
	m, err := NewManager(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	bad, _ := managedCall(t, "call-bad")
	bad.Pipeline.MaxUtteranceDuration = time.Hour
	if _, err := m.Start(bad, nil); err == nil {
		t.Fatal("an unsafe configuration started")
	}
	good, c := managedCall(t, "call-good")
	done := newEnded()
	if _, err := m.Start(good, done.record); err != nil {
		t.Fatalf("the slot was not freed: %v", err)
	}
	c.leg.hangUp()
	done.wait(t)
}

// Shutdown: no new calls; calls that end in time end on their own; the rest
// are cancelled at the deadline, and every session has ended when it returns.
func TestManager_ShutdownDrainsThenCancels(t *testing.T) {
	t.Parallel()

	t.Run("calls that end in time", func(t *testing.T) {
		t.Parallel()
		m, _ := NewManager(2)
		done := newEnded()
		cfg, c := managedCall(t, "call-a")
		if _, err := m.Start(cfg, done.record); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- m.Shutdown(context.Background()) }()
		// The probe reuses the live call's id: refused as a duplicate before
		// the manager closes and as closed after, it can never start a call.
		probe, _ := managedCall(t, "call-a")
		waitFor(t, "new calls to be refused", func() bool {
			_, err := m.Start(probe, nil)
			return errors.Is(err, ErrManagerClosed)
		})
		c.leg.hangUp()
		if err := <-result; err != nil {
			t.Errorf("Shutdown: %v, want nil when every call ended on its own", err)
		}
		if sum := done.wait(t); sum.EndReason != EndCallEnded {
			t.Errorf("the call ended %q, want the caller's hang-up", sum.EndReason)
		}
	})

	t.Run("calls still live at the deadline", func(t *testing.T) {
		t.Parallel()
		m, _ := NewManager(2)
		done := newEnded()
		cfg, _ := managedCall(t, "call-a")
		if _, err := m.Start(cfg, done.record); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // the deadline has passed
		if err := m.Shutdown(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Shutdown: %v, want the deadline's error", err)
		}
		if n := m.Active(); n != 0 {
			t.Errorf("%d sessions still live after Shutdown returned", n)
		}
		// onEnd has run before Shutdown returned (VA-10 review M2).
		done.mu.Lock()
		got := len(done.sums)
		done.mu.Unlock()
		if got != 1 {
			t.Fatalf("Shutdown returned with %d of 1 summaries delivered", got)
		}
		if sum := done.wait(t); sum.EndReason != EndCancelled {
			t.Errorf("the call ended %q, want cancelled", sum.EndReason)
		}
	})
}

// ---- the session's measurements (VA-10c) -------------------------------------

func TestMetrics_ACallIsMeasuredByCodesOnly(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	sm := NewMetrics(nil)
	c := e2eCall(t, callOpts{
		clock: clock, metrics: sm, silence: SilencePolicy{Window: 6 * time.Second, Reprompts: 2},
		stt: []heard{{hang: true}},
	})
	clock.BlockUntil(1) // silence, after OPEN-1
	clock.Advance(6 * time.Second)
	waitFor(t, "SIL-1", func() bool { return c.tts.openedCount() >= 3 })
	c.settled(t)

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, approvedUtterance)
	expireGrace(clock)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 4 })
	c.carrier.hangUp()
	c.ended(t)

	if n := sm.CallsStarted.Total(); n != 1 {
		t.Errorf("%d calls started", n)
	}
	if n := sm.CallsEnded.Value(EndCallEnded); n != 1 {
		t.Errorf("call_ended counted %d times", n)
	}
	if n := sm.SilenceReprompts.Total(); n != 1 {
		t.Errorf("%d silence reprompts counted, want 1", n)
	}
	if n := sm.ChargedFaults.Value(FaultRecognitionNoResult); n != 1 {
		t.Errorf("recognition_no_result charged %d times, want 1", n)
	}
	afterTheCall(t, c)
}

// Every label value is a declared lowercase code: bounded, never a caller's
// identity or words.
func TestMetrics_EveryLabelIsADeclaredCode(t *testing.T) {
	t.Parallel()
	for _, v := range append(endReasons(), faultKinds()...) {
		for _, r := range v {
			if (r < 'a' || r > 'z') && r != '_' {
				t.Errorf("%q is not a lowercase code", v)
				break
			}
		}
	}
	if n := len(endReasons()) + len(faultKinds()); n > 20 {
		t.Errorf("%d label values; keep the vocabulary small", n)
	}
}

// Every call's end is counted once, however it ends (VA-10 review H1): ends
// through the fault budget and inactivity set their reason before the call is
// finished, and were missed.
func TestMetrics_EveryEndIsCounted(t *testing.T) {
	t.Parallel()

	t.Run("fault budget", func(t *testing.T) {
		t.Parallel()
		clock := rt.NewFakeClock(time.Time{})
		sm := NewMetrics(nil)
		c := e2eCall(t, callOpts{clock: clock, metrics: sm, faultBudget: 1, stt: []heard{{hang: true}, {hang: true}}})
		for i := range 2 {
			c.callerStarts(t)
			s := c.transcribing(t, i)
			reachDeadline(t, clock, s, approvedUtterance)
			expireGrace(clock)
			if i == 0 {
				waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
				c.settled(t)
			}
		}
		if sum := c.ended(t); sum.EndReason != EndFaultBudget {
			t.Fatalf("the call ended %q", sum.EndReason)
		}
		if n := sm.CallsEnded.Value(EndFaultBudget); n != 1 {
			t.Errorf("fault_budget counted %d times, want 1", n)
		}
		if n := sm.CallsEnded.Total(); n != 1 {
			t.Errorf("%d ends counted for one call", n)
		}
		// The metric is exactly the budget's charges (review M1).
		if n := sm.ChargedFaults.Value(FaultRecognitionNoResult); n != 2 {
			t.Errorf("recognition_no_result charged %d times, want 2", n)
		}
		afterTheCall(t, c)
	})

	t.Run("inactivity", func(t *testing.T) {
		t.Parallel()
		clock := rt.NewFakeClock(time.Time{})
		sm := NewMetrics(nil)
		c := e2eCall(t, callOpts{clock: clock, metrics: sm, silence: SilencePolicy{Window: 6 * time.Second, Reprompts: 0}})
		clock.BlockUntil(1) // silence, after OPEN-1
		clock.Advance(6 * time.Second)
		if sum := c.ended(t); sum.EndReason != EndInactivity {
			t.Fatalf("the call ended %q", sum.EndReason)
		}
		if n := sm.CallsEnded.Value(EndInactivity); n != 1 || sm.CallsEnded.Total() != 1 {
			t.Errorf("inactivity counted %d times (%d in all), want once", n, sm.CallsEnded.Total())
		}
		afterTheCall(t, c)
	})
}
