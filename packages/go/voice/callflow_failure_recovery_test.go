package voice

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-3: provider failure, then recovery on the next turn
// ---------------------------------------------------------------------------
//
// Each fault hits the FIRST turn only, through test-only wrappers that route
// the first call to a faulty stand-in and every later call to a clean one. So
// recovery is real: the second turn runs the same pipeline, the same session
// and the same engine, with providers that now work.
//
// Two recorded gaps shape what the orchestrator side does here:
//   - G8: if the engine is told of the fault (EventFault, R7) it enters its
//     "error" state, which nothing recovers: the next utterance is ignored and
//     a speech-complete is refused ("error -> listening is not declared"). So
//     these scenarios do NOT send it.
//   - The policy is therefore open. For a fault AFTER the engine planned an
//     answer, the driver closes the failed turn as spoken (R3), the one event
//     that returns the engine to listening. That is a CANDIDATE orchestrator
//     policy recorded for the owner, not a decided behaviour, and it says
//     nothing to the caller (no fallback wording is invented: G4).

// firstFailsSTT routes the first recognition stream to first, the rest to rest.
type firstFailsSTT struct {
	first, rest *recordingSTT
	calls       atomic.Int64
}

func (f *firstFailsSTT) ID() speech.ProviderID             { return f.rest.ID() }
func (f *firstFailsSTT) Capabilities() speech.Capabilities { return f.rest.Capabilities() }
func (f *firstFailsSTT) OpenSTT(ctx context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	if f.calls.Add(1) == 1 {
		return f.first.OpenSTT(ctx, cfg)
	}
	return f.rest.OpenSTT(ctx, cfg)
}

// firstFailsTTS routes the first synthesis stream to first, the rest to rest.
type firstFailsTTS struct {
	first, rest *recordingTTS
	calls       atomic.Int64
}

func (f *firstFailsTTS) ID() speech.ProviderID             { return f.rest.ID() }
func (f *firstFailsTTS) Capabilities() speech.Capabilities { return f.rest.Capabilities() }
func (f *firstFailsTTS) OpenTTS(ctx context.Context, cfg speech.TTSConfig) (speech.TTSStream, error) {
	if f.calls.Add(1) == 1 {
		return f.first.OpenTTS(ctx, cfg)
	}
	return f.rest.OpenTTS(ctx, cfg)
}

// firstFailsGenerator fails the first generation, then delegates.
type firstFailsGenerator struct {
	err   error
	inner *scriptedGenerator
	calls atomic.Int64
}

func (g *firstFailsGenerator) Generate(ctx context.Context, spec rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error) {
	if g.calls.Add(1) == 1 {
		return nil, g.err
	}
	return g.inner.Generate(ctx, spec, sinks...)
}

// faultCase is one provider fault injected into the first turn.
type faultCase struct {
	name string
	// afterPlanning: the engine had already planned an answer when it failed.
	afterPlanning bool
	stt           *recordingSTT // a faulty first recogniser, or nil
	tts           *recordingTTS // a faulty first synthesiser, or nil
	genErr        error         // a failing first generation, or nil
	turnTimeout   time.Duration

	// How the faulted turn is reported (G7, G10). The stand-ins report no
	// failure of their own (no Err method), so a recogniser that dies is
	// indistinguishable from silence here.
	outcome TurnOutcome
	reason  string
}

func faultCases() []faultCase {
	sttID, ttsID := speech.ProviderID("stt-test"), speech.ProviderID("tts-test")
	tts := func(r *recordingTTS) *recordingTTS { r.id, r.framesPerChunk = ttsID, 1; return r }
	return []faultCase{
		{
			name: "recogniser crashes", stt: &recordingSTT{id: sttID, fault: "crash", afterAudio: true, segments: clearSegments()},
			outcome: OutcomeCompleted, reason: ReasonEmptyTranscript,
		},
		{
			name: "recogniser returns invalid output", stt: &recordingSTT{id: sttID, fault: "invalid", afterAudio: true, segments: clearSegments()},
			outcome: OutcomeCompleted, reason: ReasonEmptyTranscript,
		},
		{
			name: "synthesiser missing", afterPlanning: true,
			tts:     tts(&recordingTTS{openErr: fmt.Errorf("%w: piper is not installed", speech.ErrProviderUnavailable)}),
			outcome: OutcomeFailed, reason: ReasonStartFailed,
		},
		{
			name: "synthesiser crashes", afterPlanning: true, tts: tts(&recordingTTS{audioFault: "crash"}),
			outcome: OutcomeFailed, reason: ReasonInvalidOutput,
		},
		{
			name: "synthesiser refuses every chunk", afterPlanning: true,
			tts:     tts(&recordingTTS{synthErr: fmt.Errorf("%w: unsupported voice", speech.ErrInvalidAudio)}),
			outcome: OutcomeFailed, reason: ReasonInvalidOutput,
		},
		{
			name: "synthesiser hangs", afterPlanning: true, tts: tts(&recordingTTS{audioFault: "hang"}), turnTimeout: 600 * time.Millisecond,
			outcome: OutcomeTimeout, reason: ReasonTurnTimeout,
		},
		{
			name: "language model unavailable", afterPlanning: true,
			genErr:  fmt.Errorf("%w: no model is available", rt.ErrProviderUnavailable),
			outcome: OutcomeFailed, reason: ReasonUnavailable,
		},
	}
}

// newFaultedCallFlow builds a call flow whose first turn meets the fault. The
// returned func counts the calls that reached the first-call wrapper.
func newFaultedCallFlow(t *testing.T, fc faultCase) (*callFlow, func() int64) {
	t.Helper()
	base := newHarness(t, harnessOpts{segments: clearSegments(), turnTimeout: fc.turnTimeout})
	cfg := base.pipeline.cfg

	reg := newRegistry(t, ModeDevelopment)
	firstCalls := func() int64 { return 0 }
	var stt speech.STTProvider = base.stt
	if fc.stt != nil {
		w := &firstFailsSTT{first: fc.stt, rest: base.stt}
		stt, firstCalls = w, w.calls.Load
	}
	if err := reg.RegisterSTT(stt, sttSpec()); err != nil {
		t.Fatalf("RegisterSTT: %v", err)
	}
	var tts speech.TTSProvider = base.tts
	if fc.tts != nil {
		w := &firstFailsTTS{first: fc.tts, rest: base.tts}
		tts, firstCalls = w, w.calls.Load
	}
	ttsSpec := sttSpec()
	ttsSpec.Engine = "piper"
	ttsSpec.Model = ModelIdentity{Model: ModelID("test-voice")}
	if err := reg.RegisterTTS(tts, ttsSpec); err != nil {
		t.Fatalf("RegisterTTS: %v", err)
	}
	cfg.Registry = reg
	if fc.genErr != nil {
		w := &firstFailsGenerator{err: fc.genErr, inner: base.gen}
		cfg.Generator, firstCalls = w, w.calls.Load
	}
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	base.pipeline = p
	return wireCallFlow(t, base, newTurnsIntel([2]int{1, 3}, [2]int{11, 13})), firstCalls
}

func TestCallFlow_ProviderFailureThenTheNextTurnIsAnswered(t *testing.T) {
	t.Parallel()
	for _, fc := range faultCases() {
		t.Run(fc.name, func(t *testing.T) {
			t.Parallel()
			c, firstCalls := newFaultedCallFlow(t, fc)
			c.answer(t)
			c.start(t)

			// Turn 1 meets the fault, and is reported for what it was.
			c.feed(t, 3)
			first := c.turns.nextReport(t, 20*time.Second)
			if first.Outcome != fc.outcome || first.Reason != fc.reason {
				t.Errorf("the faulted turn was reported %s (%s), want %s (%s)", first.Outcome, first.Reason, fc.outcome, fc.reason)
			}
			if first.Planned != fc.afterPlanning || first.FramesSpoken != 0 {
				t.Errorf("the faulted turn's report %+v: want planned=%t and nothing spoken", first, fc.afterPlanning)
			}
			if c.fsm.Terminal() {
				t.Fatalf("a %s ended the call (state %s)", fc.name, c.fsm.State())
			}
			waitListening(t, c)
			assertFaultInjected(t, c, fc, firstCalls())
			if fc.afterPlanning {
				// Candidate orchestrator policy (see the file comment).
				if step := c.driver.AnswerSpoken(); step.Err != nil || step.State != conversation.StateListening {
					t.Fatalf("closing the failed turn: state %v, err %v", step.State, step.Err)
				}
			}
			heardBefore := c.out.count()

			// Turn 2: the same session, providers now working.
			c.feed(t, 10)
			if out := c.turns.next(t, 20*time.Second); out != OutcomeCompleted {
				t.Fatalf("the turn after the fault ended %s, want completed", out)
			}
			us := c.utterances()
			last := us[len(us)-1]
			if last.Plan.Action != conversation.ActionRespond {
				t.Fatalf("after the fault the engine planned %v (%q), want respond", last.Plan.Action, last.Plan.Reason)
			}
			if c.out.count() <= heardBefore {
				t.Error("the caller heard nothing on the turn after the fault")
			}
			if c.fsm.Terminal() || c.fsm.State() != StateListening {
				t.Errorf("after recovery the session is in %s, want listening", c.fsm.State())
			}
			assertDeclaredHistory(t, c.fsm)
		})
	}
}

// assertFaultInjected proves the first turn met the faulty stand-in, not the
// clean one, and that the caller heard nothing from it.
func assertFaultInjected(t *testing.T, c *callFlow, fc faultCase, firstCalls int64) {
	t.Helper()
	if firstCalls != 1 {
		t.Errorf("the faulty provider was called %d times in the first turn, want 1", firstCalls)
	}
	switch {
	case fc.stt != nil:
		if n := fc.stt.opened.Load(); n != 1 {
			t.Errorf("the faulty recogniser opened %d streams, want 1", n)
		}
		if n := len(c.utterances()); n != 0 {
			t.Errorf("a failed recognition reached the engine %d times, want 0", n)
		}
	case fc.tts != nil:
		if n := fc.tts.streamCount(); fc.tts.openErr == nil && n != 1 {
			t.Errorf("the faulty synthesiser opened %d streams, want 1", n)
		}
		if n := c.tts.streamCount(); n != 0 {
			t.Errorf("the clean synthesiser served the faulted turn (%d streams)", n)
		}
	case fc.genErr != nil:
		if n := c.gen.started.Load(); n != 0 {
			t.Errorf("the clean generator served the faulted turn (%d starts)", n)
		}
	}
	if n := c.out.count(); n != 0 {
		t.Errorf("%d frames reached the caller from the faulted turn", n)
	}
}

// waitListening waits for the session to return to listening after a turn.
func waitListening(t *testing.T, c *callFlow) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for c.fsm.State() != StateListening {
		if c.fsm.Terminal() || time.Now().After(deadline) {
			t.Fatalf("the session is in %s, want listening", c.fsm.State())
		}
		time.Sleep(time.Millisecond)
	}
}

// A recogniser that is not installed at all cannot open any turn: the session
// ends rather than listening to a caller it can never hear (the existing
// contract, TestFailure_STTProviderMissing), and the engine is told the call
// ended (R8).
func TestCallFlow_AMissingRecogniserEndsTheCall(t *testing.T) {
	t.Parallel()
	missing := &recordingSTT{
		id:      speech.ProviderID("stt-test"),
		openErr: fmt.Errorf("%w: whisper.cpp is not installed", speech.ErrProviderUnavailable),
	}
	c, _ := newFaultedCallFlow(t, faultCase{stt: missing})
	c.answer(t)
	c.start(t)
	c.feed(t, 3)
	select {
	case <-c.pipeline.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the session did not end without a recogniser")
	}
	if !c.fsm.Terminal() {
		t.Errorf("without a recogniser the session is in %s, want a terminal state", c.fsm.State())
	}
	if err := c.pipeline.Err(); err == nil || !errors.Is(err, ErrProviderUnavailable) {
		t.Errorf("Err() = %v, want ErrProviderUnavailable", err)
	}
	wantStep(t, "call ended", c.driver.CallerHungUp(), conversation.ActionEnd, conversation.StateEnded)
	assertDeclaredHistory(t, c.fsm)
}
