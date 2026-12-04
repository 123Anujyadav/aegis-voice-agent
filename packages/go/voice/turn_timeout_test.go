package voice

import (
	"context"
	"fmt"
	"testing"
	"time"

	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// G7: a turn the turn timeout reclaims is reported as a timeout
// ---------------------------------------------------------------------------
//
// OutcomeTimeout was declared and never reported: a turn reclaimed by
// TurnTimeout reached observers and metrics as completed, so a wedged provider
// looked like a successful answer.

// assertTimedOut checks one turn was reported as a timeout, everywhere a turn
// outcome is visible, and that the call went on.
func assertTimedOut(t *testing.T, h *harness) {
	t.Helper()

	h.obs.mu.Lock()
	outcome, reason := h.obs.outcome, h.obs.reason
	h.obs.mu.Unlock()
	if outcome != OutcomeTimeout || reason != ReasonTurnTimeout {
		t.Errorf("the turn was reported %s (%s), want %s (%s)", outcome, reason, OutcomeTimeout, ReasonTurnTimeout)
	}
	if got := h.metrics.TurnsCompleted.Value(string(OutcomeTimeout)); got != 1 {
		t.Errorf("%d turns counted as timed out, want 1", got)
	}
	if got := h.metrics.TurnsCompleted.Value(string(OutcomeCompleted)); got != 0 {
		t.Errorf("%d turns counted as completed, want 0", got)
	}
	// A timeout is not a provider fault: nothing failed, the turn ran out of
	// time (review of G7/G10).
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a timed-out turn recorded a fault: %v", err)
	}

	// The session went back to listening, and says why.
	if h.fsm.Terminal() {
		t.Fatalf("a timed-out turn ended the call (state %s)", h.fsm.State())
	}
	history := h.fsm.History()
	last := history[len(history)-1]
	if last.To != StateListening || last.Reason != ReasonTurnTimeout {
		t.Errorf("the turn ended %s -> %s (%s), want -> listening (%s)", last.From, last.To, last.Reason, ReasonTurnTimeout)
	}
}

func TestTurnTimeout_AHungSynthesiserIsReportedAsATimeout(t *testing.T) {
	t.Parallel()

	h := runFailure(t, harnessOpts{ttsFault: "hang", turnTimeout: 400 * time.Millisecond}, 20*time.Second)
	defer func() { _ = h.pipeline.Disconnect() }()

	if len(h.tts.submissions()) == 0 {
		t.Fatal("no text reached the synthesiser; the hang was not exercised")
	}
	if n := h.out.count(); n != 0 {
		t.Errorf("%d frames arrived from a synthesiser that produced none", n)
	}
	assertTimedOut(t, h)
}

func TestTurnTimeout_AStalledModelIsReportedAsATimeout(t *testing.T) {
	t.Parallel()

	// The model's tokens come far slower than the turn allows.
	h := runFailure(t, harnessOpts{
		tokens: []string{"Your balance", " is ready."}, tokenGap: 5 * time.Second,
		turnTimeout: 400 * time.Millisecond,
	}, 20*time.Second)
	defer func() { _ = h.pipeline.Disconnect() }()

	if h.gen.started.Load() == 0 {
		t.Fatal("generation never started; the stall was not exercised")
	}
	assertTimedOut(t, h)
}

// The control: a turn that finishes inside its budget is still completed.
func TestTurnTimeout_ATurnThatFinishesInTimeIsCompleted(t *testing.T) {
	t.Parallel()

	h := runFailure(t, harnessOpts{turnTimeout: 10 * time.Second}, 20*time.Second)
	defer func() { _ = h.pipeline.Disconnect() }()

	h.obs.mu.Lock()
	outcome, reason := h.obs.outcome, h.obs.reason
	h.obs.mu.Unlock()
	if outcome != OutcomeCompleted || reason != ReasonOK {
		t.Errorf("an answered turn was reported %s (%s), want completed (ok)", outcome, reason)
	}
	if got := h.metrics.TurnsCompleted.Value(string(OutcomeTimeout)); got != 0 {
		t.Errorf("%d turns counted as timed out for an answered turn", got)
	}
}

// A call that ends while a turn is waiting on a hung provider is not a timeout:
// the session ended first, and the turn reports no outcome of its own.
func TestTurnTimeout_HangingUpBeforeTheTimeoutIsNotATimeout(t *testing.T) {
	t.Parallel()

	h := newHarness(t, harnessOpts{ttsFault: "hang", turnTimeout: 5 * time.Second})
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.feed(t, 4)
	deadline := time.Now().Add(10 * time.Second)
	for len(h.tts.submissions()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no text reached the hung synthesiser")
		}
		time.Sleep(time.Millisecond)
	}

	if err := h.pipeline.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	<-h.pipeline.Done()

	if got := h.metrics.TurnsCompleted.Value(string(OutcomeTimeout)); got != 0 {
		t.Errorf("%d turns counted as timed out after a hang-up", got)
	}
	// Nothing was reported as completed at all: the turn did not complete.
	for _, e := range h.obs.order() {
		if e == "turn_complete" {
			t.Error("a turn cut short by a hang-up was reported to OnTurnComplete")
		}
	}
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a hang-up recorded a fault: %v", err)
	}
}

// stuckOpenTTS is a voice that never finishes opening: OpenTTS returns only when
// the turn's context ends, with the error a real adapter gives then.
type stuckOpenTTS struct{ *recordingTTS }

func (s stuckOpenTTS) OpenTTS(ctx context.Context, _ speech.TTSConfig) (speech.TTSStream, error) {
	<-ctx.Done()
	return nil, fmt.Errorf("%w: %w", speech.ErrProviderUnavailable, ctx.Err())
}

// newHarnessWithTTS is newHarness with a different voice registered.
func newHarnessWithTTS(t *testing.T, o harnessOpts, tts speech.TTSProvider) *harness {
	t.Helper()
	h := newHarness(t, o)
	cfg := h.pipeline.cfg
	reg := newRegistry(t, ModeDevelopment)
	if err := reg.RegisterSTT(h.stt, sttSpec()); err != nil {
		t.Fatalf("RegisterSTT: %v", err)
	}
	spec := sttSpec()
	spec.Engine = "piper"
	spec.Model = ModelIdentity{Model: ModelID("test-voice")}
	if err := reg.RegisterTTS(tts, spec); err != nil {
		t.Fatalf("RegisterTTS: %v", err)
	}
	cfg.Registry = reg
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	return h
}

// A voice that fails to open BECAUSE the turn ran out of time timed out; it is
// not reported as a provider failure.
func TestTurnTimeout_AVoiceThatNeverOpensIsReportedAsATimeout(t *testing.T) {
	t.Parallel()

	stuck := stuckOpenTTS{&recordingTTS{id: speech.ProviderID("tts-test"), framesPerChunk: 1}}
	h := newHarnessWithTTS(t, harnessOpts{turnTimeout: 400 * time.Millisecond}, stuck)
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.pipeline.Disconnect() }()
	h.feed(t, 4)
	h.obs.waitTurn(t, 20*time.Second)

	assertTimedOut(t, h)
}
