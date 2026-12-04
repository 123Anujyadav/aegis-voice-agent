package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/media"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-5a: speech the agent starts itself
// ---------------------------------------------------------------------------
//
// Every sentence spoken here is a TEST PLACEHOLDER. No caller-facing wording is
// approved (docs/voice/G4-G5-CALLER-WORDING-PROPOSAL.md is a proposal), so
// nothing in this file is, or resembles, an announcement or a prompt.

// placeholder is test-only text in two clauses.
const placeholder = "Test placeholder clause one. Test placeholder clause two."

// speakObserver records outcomes, turn reports and speech reports.
type speakObserver struct {
	*recordingObserver

	mu      sync.Mutex
	speaks  []SpeakReport
	arrived chan SpeakReport
}

func newSpeakObserver() *speakObserver {
	return &speakObserver{recordingObserver: newObserver(), arrived: make(chan SpeakReport, 16)}
}

// Compile-time proof that a speech report observer is also a pipeline observer.
var _ SpeakReportObserver = (*speakObserver)(nil)

func (o *speakObserver) OnSpeakReport(r SpeakReport) {
	o.mu.Lock()
	o.speaks = append(o.speaks, r)
	o.mu.Unlock()
	select {
	case o.arrived <- r:
	default:
	}
}

func (o *speakObserver) next(t *testing.T, d time.Duration) SpeakReport {
	t.Helper()
	select {
	case r := <-o.arrived:
		return r
	case <-time.After(d):
		t.Fatalf("no speech report within %s", d)
		return SpeakReport{}
	}
}

func (o *speakObserver) all() []SpeakReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]SpeakReport(nil), o.speaks...)
}

// withSpeakObserver rebuilds the harness's pipeline around a speech observer.
func withSpeakObserver(t *testing.T, h *harness) *speakObserver {
	t.Helper()
	obs := newSpeakObserver()
	cfg := h.pipeline.cfg
	cfg.Observer = obs
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline, h.obs = p, obs.recordingObserver
	return obs
}

func startSpeaking(t *testing.T, h *harness) {
	t.Helper()
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = h.pipeline.Disconnect() })
}

func speakReq(interruptible bool) SpeakRequest {
	return SpeakRequest{ID: "test-placeholder", Text: placeholder, Interruptible: interruptible}
}

// noTurnReported checks a speech never shows as a caller turn.
func noTurnReported(t *testing.T, h *harness) {
	t.Helper()
	for _, e := range h.obs.order() {
		if e == "turn_complete" || e == "tts_submit" {
			t.Errorf("a speech reached the caller-turn callbacks (%s)", e)
		}
	}
	if got := h.metrics.TurnsCompleted.Total(); got != 0 {
		t.Errorf("a speech was counted as %d completed caller turns", got)
	}
}

// ---- completion -------------------------------------------------------------

func TestSpeak_CompletesAndReportsWhatWasSpoken(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{framesPerChunk: 3})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r := obs.next(t, 20*time.Second)
	if r.ID != "test-placeholder" || r.Outcome != OutcomeCompleted || r.Reason != ReasonOK {
		t.Fatalf("speech reported %+v, want completed (ok)", r)
	}
	if got := uint64(h.out.count()); r.FramesSpoken != got || got == 0 {
		t.Errorf("report says %d frames spoken; media received %d", r.FramesSpoken, got)
	}
	// Both clauses reached the voice, in order.
	if subs := h.tts.submissions(); len(subs) != 2 {
		t.Errorf("%d clauses synthesised, want 2", len(subs))
	}
	waitState(t, h, StateListening)
	wantPath(t, h, StateListening, StateSynthesizing, StateSpeaking, StateListening)
	noTurnReported(t, h)
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a completed speech recorded a fault: %v", err)
	}
}

// The caller is heard as usual once the agent has finished speaking.
func TestSpeak_TheCallerIsHeardAfterwards(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	obs := withSpeakObserver(t, h)
	// Hold the scripted onset back until the speech is over.
	h.intel.onsetAt, h.intel.endAt = 2, 4
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	if r := obs.next(t, 20*time.Second); r.Outcome != OutcomeCompleted {
		t.Fatalf("speech reported %+v", r)
	}
	waitState(t, h, StateListening)
	h.feed(t, 5)
	h.obs.waitTurn(t, 20*time.Second)
	h.obs.mu.Lock()
	outcome := h.obs.outcome
	h.obs.mu.Unlock()
	if outcome != OutcomeCompleted {
		t.Errorf("the caller's turn after the speech ended %s", outcome)
	}
}

// ---- refusals: nothing starts, the error says why ---------------------------

func TestSpeak_RefusesWhenItCannotSpeak(t *testing.T) {
	t.Parallel()

	t.Run("before Start", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{})
		if err := h.pipeline.Speak(speakReq(true)); !errors.Is(err, ErrSpeakRefused) {
			t.Fatalf("Speak before Start: %v, want ErrSpeakRefused", err)
		}
	})

	t.Run("no words or no id", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{})
		startSpeaking(t, h)
		for _, req := range []SpeakRequest{
			{ID: "test-placeholder", Text: "   "},
			{ID: "", Text: placeholder},
		} {
			if err := h.pipeline.Speak(req); !errors.Is(err, ErrSpeakRefused) {
				t.Errorf("Speak(%q, %q): %v, want ErrSpeakRefused", req.ID, req.Text, err)
			}
		}
	})

	t.Run("while the caller holds the floor", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{sttFault: "hang"})
		startSpeaking(t, h)
		h.feed(t, 4)
		waitState(t, h, StateTranscribing)
		if err := h.pipeline.Speak(speakReq(true)); !errors.Is(err, ErrSpeakRefused) {
			t.Fatalf("Speak over a caller's turn: %v, want ErrSpeakRefused", err)
		}
		if h.fsm.State() != StateTranscribing {
			t.Errorf("a refused speech moved the session to %s", h.fsm.State())
		}
	})

	t.Run("while already speaking", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{framesPerChunk: 40, sinkDelay: 20 * time.Millisecond})
		withSpeakObserver(t, h)
		startSpeaking(t, h)
		if err := h.pipeline.Speak(speakReq(true)); err != nil {
			t.Fatalf("Speak: %v", err)
		}
		if err := h.pipeline.Speak(speakReq(true)); !errors.Is(err, ErrSpeakRefused) {
			t.Fatalf("a second Speak over the first: %v, want ErrSpeakRefused", err)
		}
	})

	t.Run("after the call ended", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{})
		startSpeaking(t, h)
		_ = h.pipeline.Disconnect()
		<-h.pipeline.Done()
		if err := h.pipeline.Speak(speakReq(true)); !errors.Is(err, ErrSpeakRefused) {
			t.Fatalf("Speak after Disconnect: %v, want ErrSpeakRefused", err)
		}
	})

	t.Run("governance denies it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{deny: true})
		startSpeaking(t, h)
		err := h.pipeline.Speak(speakReq(true))
		if !errors.Is(err, ErrSpeakRefused) || !errors.Is(err, ErrSpeakDenied) {
			t.Fatalf("a denied Speak: %v, want ErrSpeakRefused and ErrSpeakDenied", err)
		}
		if h.fsm.State() != StateListening || len(h.tts.submissions()) != 0 {
			t.Errorf("a denied speech moved the session (%s) or reached the voice", h.fsm.State())
		}
	})
}

// ---- interruption -----------------------------------------------------------

// newSpeakBargeHarness is the barge-in harness with no caller turn scripted:
// the only thing the caller does is talk over the agent.
func newSpeakBargeHarness(t *testing.T) (*bargeHarness, *speakObserver) {
	t.Helper()
	b := newBargeHarness(t, bargeOpts{framesPerChunk: 60, sinkDelay: 5 * time.Millisecond})
	b.intel.onsetAt, b.intel.endAt = 0, 0
	obs := withSpeakObserver(t, b.harness)
	startSpeaking(t, b.harness)
	return b, obs
}

// talkOver feeds frames until the agent is heard, then arms a barge-in.
func talkOver(t *testing.T, b *bargeHarness) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for b.out.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the speech never reached the caller")
		}
		b.feed(t, 1)
		time.Sleep(2 * time.Millisecond)
	}
	b.intel.mu.Lock()
	b.intel.bargeAt = b.intel.frames + 1
	b.intel.mu.Unlock()
	b.feed(t, 1)
}

func TestSpeak_InterruptibleSpeechYieldsToTheCaller(t *testing.T) {
	t.Parallel()
	b, obs := newSpeakBargeHarness(t)

	if err := b.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	talkOver(t, b)
	r := obs.next(t, 20*time.Second)
	if r.Outcome != OutcomeInterrupted || r.Reason != ReasonBargeIn {
		t.Fatalf("speech reported %+v, want interrupted (barge_in)", r)
	}
	if b.pipeline.BargeIns() != 1 {
		t.Errorf("%d barge-ins delivered, want 1", b.pipeline.BargeIns())
	}
	// The rest of the speech never reaches the caller. Counted on the speech's
	// own synthesis stream (the first): the barge-in frame is also a speech
	// onset, so the caller's words open a turn that is answered on another.
	before := b.out.countFrom(0)
	time.Sleep(200 * time.Millisecond)
	if after := b.out.countFrom(0); after != before {
		t.Errorf("%d frames of an interrupted speech reached the caller afterwards", after-before)
	}
	if !historyHas(b.fsm, StateInterrupted) {
		t.Errorf("the session never passed through interrupted (now %s)", b.fsm.State())
	}
	if err := b.pipeline.Err(); err != nil {
		t.Errorf("a barge-in on a speech recorded a fault: %v", err)
	}
}

// Non-interruptible speech (an announcement) is not cut off by the caller: the
// barge-in is refused and the speech plays to its end.
func TestSpeak_NonInterruptibleSpeechIsNotCutOff(t *testing.T) {
	t.Parallel()
	b, obs := newSpeakBargeHarness(t)

	if err := b.pipeline.Speak(speakReq(false)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	generation := b.pipeline.Generation()
	talkOver(t, b)
	// Keep the caller talking for a while.
	for i := 0; i < 5; i++ {
		b.feed(t, 1)
		time.Sleep(2 * time.Millisecond)
	}
	r := obs.next(t, 30*time.Second)
	if r.Outcome != OutcomeCompleted {
		t.Fatalf("non-interruptible speech reported %+v, want completed", r)
	}
	if b.pipeline.BargeIns() != 0 || b.pipeline.Generation() != generation {
		t.Errorf("the caller cut off non-interruptible speech (%d barge-ins, generation %d -> %d)",
			b.pipeline.BargeIns(), generation, b.pipeline.Generation())
	}
	if got := b.pipeline.interrupts.RefusedUnyielding(); got == 0 {
		t.Error("no barge-in was refused as unyielding; the caller was not exercised")
	}
	// All of it was heard: two clauses of 60 frames.
	if r.FramesSpoken != 120 {
		t.Errorf("%d frames spoken, want all 120", r.FramesSpoken)
	}
	if historyHas(b.fsm, StateInterrupted) {
		t.Error("the session passed through interrupted during non-interruptible speech")
	}
}

// Once non-interruptible speech has ended, barge-in works again.
func TestSpeak_BargeInWorksAgainAfterNonInterruptibleSpeech(t *testing.T) {
	t.Parallel()
	b, obs := newSpeakBargeHarness(t)

	if err := b.pipeline.Speak(SpeakRequest{ID: "test-short", Text: "Test placeholder.", Interruptible: false}); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	if r := obs.next(t, 20*time.Second); r.Outcome != OutcomeCompleted {
		t.Fatalf("first speech reported %+v", r)
	}
	waitState(t, b.harness, StateListening)

	if err := b.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("second Speak: %v", err)
	}
	talkOver(t, b)
	if r := obs.next(t, 20*time.Second); r.Outcome != OutcomeInterrupted {
		t.Fatalf("interruptible speech after an unyielding one reported %+v, want interrupted", r)
	}
}

// ---- cancellation, timeout, provider failure ------------------------------

func TestSpeak_HangingUpCancelsTheSpeech(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{framesPerChunk: 40, sinkDelay: 20 * time.Millisecond})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for h.out.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the speech never started")
		}
		time.Sleep(time.Millisecond)
	}
	if err := h.pipeline.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	<-h.pipeline.Done()

	reports := obs.all()
	if len(reports) != 1 || reports[0].Outcome != OutcomeCancelled || reports[0].Reason != ReasonCallEnded {
		t.Fatalf("speech reports %+v, want one cancelled (call_ended)", reports)
	}
	before := h.out.count()
	time.Sleep(100 * time.Millisecond)
	if h.out.count() != before {
		t.Error("audio reached the caller after the call ended")
	}
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a hang-up during speech recorded a fault: %v", err)
	}
}

func TestSpeak_AHungVoiceTimesOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{ttsFault: "hang", turnTimeout: 400 * time.Millisecond})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(false)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r := obs.next(t, 20*time.Second)
	if r.Outcome != OutcomeTimeout || r.Reason != ReasonTurnTimeout || r.FramesSpoken != 0 {
		t.Fatalf("a hung voice's speech reported %+v, want timeout (turn_timeout)", r)
	}
	waitState(t, h, StateListening)
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a timed-out speech recorded a fault: %v", err)
	}
	// The unyielding hold ended with the speech.
	if h.pipeline.unyieldingHeld() {
		t.Error("the non-interruptible hold outlived its speech")
	}
}

func TestSpeak_ProviderFailures(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		opts   harnessOpts
		reason string
	}{
		{"voice missing", harnessOpts{ttsOpenErr: fmt.Errorf("%w: test voice absent", speech.ErrProviderUnavailable)}, ReasonStartFailed},
		{"voice refuses the text", harnessOpts{ttsSynthErr: fmt.Errorf("%w: unsupported", speech.ErrInvalidAudio)}, ReasonInvalidOutput},
		{"voice returns no audio", harnessOpts{ttsFault: "crash"}, ReasonInvalidOutput},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, c.opts)
			obs := withSpeakObserver(t, h)
			startSpeaking(t, h)
			if err := h.pipeline.Speak(speakReq(false)); err != nil {
				t.Fatalf("Speak: %v", err)
			}
			r := obs.next(t, 20*time.Second)
			if r.Outcome != OutcomeFailed || r.Reason != c.reason || r.FramesSpoken != 0 {
				t.Fatalf("speech reported %+v, want failed (%s)", r, c.reason)
			}
			waitState(t, h, StateListening)
			if err := h.pipeline.Err(); !errors.Is(err, ErrProviderFailed) && !errors.Is(err, ErrProviderUnavailable) {
				t.Errorf("a voice failure recorded %v, want a provider fault", err)
			}
			if h.pipeline.unyieldingHeld() {
				t.Error("the non-interruptible hold outlived a failed speech")
			}
			noTurnReported(t, h)
		})
	}
}

// wantPath checks the session's state history, in order, from the start.
func wantPath(t *testing.T, h *harness, want ...SessionState) {
	t.Helper()
	var got []SessionState
	for _, c := range h.fsm.History() {
		got = append(got, c.To)
	}
	if len(got) != len(want) {
		t.Fatalf("session path %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("session path %v, want %v", got, want)
		}
	}
}

// The hold belongs to one speech. Releasing another's — the late backstop of a
// speech that already ended — never lifts it. Deterministic: the hold is set
// directly rather than raced.
func TestSpeak_ReleasingAnotherSpeechsHoldLeavesThisOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	h.pipeline.floor.Lock()
	h.pipeline.unyieldingSpeech = 2
	h.pipeline.floor.Unlock()

	h.pipeline.releaseUnyielding(1)
	if !h.pipeline.unyieldingHeld() {
		t.Fatal("releasing speech 1's hold lifted speech 2's")
	}
	h.pipeline.releaseUnyielding(2)
	if h.pipeline.unyieldingHeld() {
		t.Fatal("releasing speech 2's own hold left it set")
	}
}

// By the time a speech's report arrives, its hold is gone.
func TestSpeak_TheHoldIsGoneWhenTheReportArrives(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{framesPerChunk: 20, sinkDelay: 2 * time.Millisecond})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	for i := 1; i <= 2; i++ {
		if err := h.pipeline.Speak(speakReq(false)); err != nil {
			t.Fatalf("Speak %d: %v", i, err)
		}
		if r := obs.next(t, 20*time.Second); r.Outcome != OutcomeCompleted {
			t.Fatalf("speech %d reported %+v", i, r)
		}
		if h.pipeline.unyieldingHeld() {
			t.Fatalf("speech %d: the hold was still set when its report arrived", i)
		}
		waitState(t, h, StateListening)
	}
}

// ---- review of VA-5a: backpressure, early barge-in and hang-up, no voice --

// busyTTS is a voice that refuses every clause once with backpressure, then
// takes it.
type busyTTS struct{ *recordingTTS }

func (b busyTTS) OpenTTS(ctx context.Context, cfg speech.TTSConfig) (speech.TTSStream, error) {
	s, err := b.recordingTTS.OpenTTS(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &busyStream{TTSStream: s}, nil
}

type busyStream struct {
	speech.TTSStream
	mu      sync.Mutex
	refused map[string]bool
}

func (b *busyStream) Synthesize(c speech.Chunk) error {
	b.mu.Lock()
	if b.refused == nil {
		b.refused = map[string]bool{}
	}
	first := !b.refused[c.Text]
	b.refused[c.Text] = true
	b.mu.Unlock()
	if first {
		return speech.ErrBackpressure
	}
	return b.TTSStream.Synthesize(c)
}

// A busy voice costs time, never a clause: every clause is spoken.
func TestSpeak_ABusyVoiceDropsNoClause(t *testing.T) {
	t.Parallel()
	inner := &recordingTTS{id: speech.ProviderID("tts-test"), framesPerChunk: 2}
	h := newHarnessWithTTS(t, harnessOpts{}, busyTTS{inner})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	text := "Test clause one. Test clause two. Test clause three. Test clause four."
	if err := h.pipeline.Speak(SpeakRequest{ID: "test-busy", Text: text}); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r := obs.next(t, 20*time.Second)
	if r.Outcome != OutcomeCompleted {
		t.Fatalf("speech to a busy voice reported %+v, want completed", r)
	}
	if subs := inner.submissions(); len(subs) != 4 {
		t.Errorf("%d of 4 clauses reached the voice", len(subs))
	}
}

// halfSink takes every other frame and is too far behind for the rest.
type halfSink struct {
	inner FrameSink
	mu    sync.Mutex
	n     int
}

func (s *halfSink) Deliver(ctx context.Context, f media.Frame) error {
	s.mu.Lock()
	s.n++
	drop := s.n%2 == 0
	s.mu.Unlock()
	if drop {
		return ErrBackpressure
	}
	return s.inner.Deliver(ctx, f)
}

// Speech the media could take only part of was not heard in full.
func TestSpeak_PartlyDeliveredSpeechIsNotCompleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{framesPerChunk: 4})
	obs := withSpeakObserver(t, h)
	cfg := h.pipeline.cfg
	cfg.Output = &halfSink{inner: h.out}
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(false)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r := obs.next(t, 20*time.Second)
	if r.Outcome != OutcomeFailed || r.Reason != ReasonQueueFull || r.FramesSpoken == 0 {
		t.Fatalf("partly delivered speech reported %+v, want failed (queue_full) with some frames", r)
	}
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("slow media was recorded as a provider fault: %v", err)
	}
}

// withTTSProvider re-registers the harness's providers with another voice,
// keeping the rest of its configuration (intelligence, controller, observer).
func withTTSProvider(t *testing.T, h *harness, tts speech.TTSProvider) {
	t.Helper()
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
}

// A barge-in while the voice is still opening ends the speech at once, not a
// whole synthesis (or a turn timeout) later.
func TestSpeak_ABargeInWhileTheVoiceOpensEndsItAtOnce(t *testing.T) {
	t.Parallel()
	b := newBargeHarness(t, bargeOpts{})
	b.intel.onsetAt, b.intel.endAt = 0, 0
	stuck := stuckOpenTTS{&recordingTTS{id: speech.ProviderID("tts-test"), framesPerChunk: 1}}
	withTTSProvider(t, b.harness, stuck)
	cfgTimeout := b.pipeline.cfg.TurnTimeout
	obs := withSpeakObserver(t, b.harness)
	startSpeaking(t, b.harness)

	if err := b.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	waitState(t, b.harness, StateSynthesizing)
	began := time.Now()
	b.intel.mu.Lock()
	b.intel.bargeAt = b.intel.frames + 1
	b.intel.mu.Unlock()
	b.feed(t, 1)

	r := obs.next(t, 10*time.Second)
	if r.Outcome != OutcomeInterrupted {
		t.Fatalf("speech barged in on while opening reported %+v, want interrupted", r)
	}
	if took := time.Since(began); took > cfgTimeout/2 {
		t.Errorf("the interrupted speech took %s to end (turn timeout %s)", took, cfgTimeout)
	}
	if err := b.pipeline.Err(); err != nil {
		t.Errorf("a barge-in while the voice opened recorded a fault: %v", err)
	}
}

// A hang-up while the voice is still opening ends the speech as cancelled.
func TestSpeak_HangingUpWhileTheVoiceOpensCancelsIt(t *testing.T) {
	t.Parallel()
	stuck := stuckOpenTTS{&recordingTTS{id: speech.ProviderID("tts-test"), framesPerChunk: 1}}
	h := newHarnessWithTTS(t, harnessOpts{}, stuck)
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)

	if err := h.pipeline.Speak(speakReq(false)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	waitState(t, h, StateSynthesizing)
	if err := h.pipeline.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	<-h.pipeline.Done()
	reports := obs.all()
	if len(reports) != 1 || reports[0].Outcome != OutcomeCancelled || reports[0].Reason != ReasonCallEnded {
		t.Fatalf("speech hung up on while opening reported %+v, want one cancelled (call_ended)", reports)
	}
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a hang-up while the voice opened recorded a fault: %v", err)
	}
}

// No voice registered: Speak refuses at once, naming the missing provider.
func TestSpeak_RefusesWithNoVoice(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	cfg := h.pipeline.cfg
	reg := newRegistry(t, ModeDevelopment)
	if err := reg.RegisterSTT(h.stt, sttSpec()); err != nil {
		t.Fatalf("RegisterSTT: %v", err)
	}
	cfg.Registry = reg
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	startSpeaking(t, h)

	err = h.pipeline.Speak(speakReq(true))
	if !errors.Is(err, ErrSpeakRefused) || !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("Speak with no voice: %v, want ErrSpeakRefused and ErrProviderUnavailable", err)
	}
	if h.fsm.State() != StateListening {
		t.Errorf("a refused speech moved the session to %s", h.fsm.State())
	}
}

// The words never leave the pipeline: no published event carries them.
func TestSpeak_TheTextIsNeverPublished(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)
	if err := h.pipeline.Speak(speakReq(true)); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r := obs.next(t, 20*time.Second)
	if strings.Contains(fmt.Sprintf("%+v", r), "placeholder clause") {
		t.Error("the speech report carries its text")
	}
	events := h.pub.Events()
	for i := range events {
		if strings.Contains(fmt.Sprintf("%+v", events[i]), "placeholder clause") {
			t.Errorf("published event %d carries the speech's text", i)
		}
	}
}

// SpeakTurn names the speech as its state changes do.
func TestSpeak_SpeakTurnNamesTheSpeechsStateChanges(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)
	turn, err := h.pipeline.SpeakTurn(speakReq(true))
	if err != nil || turn == "" {
		t.Fatalf("SpeakTurn: %q, %v", turn, err)
	}
	obs.next(t, 20*time.Second)
	events := h.pub.Events()
	found := false
	for i := range events {
		if events[i].Type == EventStateChanged && events[i].To == StateSynthesizing {
			found = true
			if events[i].Turn != turn {
				t.Errorf("listening -> synthesizing carries turn %q, SpeakTurn said %q", events[i].Turn, turn)
			}
		}
	}
	if !found {
		t.Fatal("no listening -> synthesizing event was published")
	}
}
