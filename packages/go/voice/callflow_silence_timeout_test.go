package voice

import (
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
)

// ---------------------------------------------------------------------------
// VA-2: silence, timeouts, quiet (non-respond) plans and cancellation
// ---------------------------------------------------------------------------
//
// Scenarios of EXISTING behaviour. Product gaps are recorded, not asserted:
// there is no reprompt after silence, no caller-facing fallback for a failed
// or unanswered turn, and the frozen engine refuses a timeout while it is
// speaking (G3, G4: docs/voice/SESSION-ORCHESTRATOR-RESPONSIBILITIES.md). No
// test below asserts the ABSENCE of a reprompt or of fallback speech, so none
// of them would have to be inverted when that behaviour is approved.

// waitAnalyzed polls until the audio script has seen n frames.
func waitAnalyzed(t *testing.T, intel *turnsIntel, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for intel.analyzed() < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d frames were analysed", intel.analyzed(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A caller who says nothing: no turn opens, no provider is asked, the session
// keeps listening. Told of the silence (R5), the engine waits.
//
// What happens when the caller speaks AFTER that is a recorded gap, not
// asserted here: the real engine, in waiting, ignores the next utterance
// ("overlap_denied"), so the caller is not heard (G6).
func TestCallFlow_SilenceOpensNoTurn(t *testing.T) {
	t.Parallel()
	intel := newTurnsIntel() // a caller who never speaks
	c := newCallFlow(t, harnessOpts{}, intel)
	c.answer(t)
	c.start(t)

	c.feed(t, 20)
	waitAnalyzed(t, intel, 20)
	if n := c.stt.opened.Load(); n != 0 {
		t.Errorf("silence opened %d recognition streams, want 0", n)
	}
	if len(c.utterances()) != 0 || c.turns.count() != 0 {
		t.Errorf("silence produced %d utterances and %d turns, want none", len(c.utterances()), c.turns.count())
	}
	if c.fsm.State() != StateListening {
		t.Errorf("after silence the session is in %s, want listening", c.fsm.State())
	}
	// The engine's answer to R5 (driver only: this does not test the pipeline).
	wantStep(t, "caller silent", c.driver.CallerSilent(), conversation.ActionWait, conversation.StateWaiting)
	if c.fsm.Terminal() {
		t.Errorf("silence ended the call (state %s)", c.fsm.State())
	}
}

// The voice accepts the answer and never produces audio: the turn timeout
// reclaims the turn, the session survives, nothing stale reaches the caller.
//
// Two recorded gaps keep this test to the pipeline's survival:
//   - G7: the pipeline never reports OutcomeTimeout; a turn reclaimed by
//     TurnTimeout reaches observers and metrics as completed, so the reported
//     outcome is deliberately not asserted;
//   - G3: what the orchestrator should then tell the engine is open: it
//     planned a response and is in speaking, and the frozen engine refuses
//     EventTimeout from speaking.
func TestCallFlow_TurnTimeoutCostsOneAnswerNotTheCall(t *testing.T) {
	t.Parallel()
	c := newCallFlow(t, harnessOpts{ttsFault: "hang", turnTimeout: 500 * time.Millisecond},
		newTurnsIntel([2]int{1, 3}))
	c.answer(t)
	c.start(t)

	began := time.Now()
	c.feed(t, 3)
	if out := c.turns.next(t, 15*time.Second); out == OutcomeFailed || out == OutcomeCancelled {
		t.Fatalf("a hung synthesiser ended the turn %s; the turn timeout should reclaim it", out)
	}
	// The hang really happened: text was submitted, no audio came back, and
	// it took the turn timeout to reclaim the turn.
	if len(c.tts.submissions()) == 0 || c.tts.producedFrames() != 0 {
		t.Fatalf("the synthesiser did not hang (%d submissions, %d frames)", len(c.tts.submissions()), c.tts.producedFrames())
	}
	if took := time.Since(began); took < 500*time.Millisecond {
		t.Errorf("the turn ended after %s, before its 500ms timeout", took)
	}
	us := c.utterances()
	if len(us) != 1 || us[0].Plan.Action != conversation.ActionRespond {
		t.Fatalf("the engine planned %+v, want one respond", us)
	}
	if c.fsm.Terminal() {
		t.Fatalf("a turn timeout ended the call (state %s)", c.fsm.State())
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.fsm.State() != StateListening {
		if time.Now().After(deadline) {
			t.Fatalf("after the timeout the session is in %s, want listening", c.fsm.State())
		}
		time.Sleep(time.Millisecond)
	}
	if n := c.out.count(); n != 0 {
		t.Errorf("%d frames reached the caller from a synthesiser that produced none", n)
	}
	assertDeclaredHistory(t, c.fsm)
}

// A clear-sounding utterance the recogniser scored at a genuine zero is noise
// to the engine: it plans a clarification, not a response. The pipeline ends
// that turn without failing it, the session keeps listening, and after the
// orchestrator closes the planned turn (R3) the engine takes the next one.
//
// Whether the clarification should be SPOKEN is a product gap (G4); this test
// asserts nothing about speech.
func TestCallFlow_ANonRespondPlanEndsTheTurnWithoutEndingTheCall(t *testing.T) {
	t.Parallel()
	c := newCallFlow(t,
		harnessOpts{segments: finalSegments("I would like to check my balance", 0)},
		newTurnsIntel([2]int{1, 3}, [2]int{11, 13}))
	c.answer(t)
	c.start(t)

	for turn := 1; turn <= 2; turn++ {
		feed := 3
		if turn == 2 {
			feed = 10
		}
		c.feed(t, feed)
		if out := c.turns.next(t, 15*time.Second); out == OutcomeFailed || out == OutcomeCancelled {
			t.Fatalf("turn %d ended %s: a clarification is not a failure", turn, out)
		}
		if c.fsm.Terminal() {
			t.Fatalf("turn %d ended the call (state %s)", turn, c.fsm.State())
		}
		step, _ := c.driver.AfterTurn(OutcomeCompleted)
		if step.Err != nil {
			t.Fatalf("turn %d: closing the planned turn was refused: %v", turn, step.Err)
		}
	}
	us := c.utterances()
	if len(us) != 2 {
		t.Fatalf("the engine received %d utterances, want 2: it did not take the next turn", len(us))
	}
	for i := range us {
		s := &us[i]
		if s.Plan.Action != conversation.ActionClarify {
			t.Errorf("utterance %d: planned %v (%q), want clarify", i+1, s.Plan.Action, s.Plan.Reason)
		}
	}
	assertDeclaredHistory(t, c.fsm)
}

// Cancelling the session ends the call at every stage: before any turn, while
// recognising, while generating, and while speaking. The session ends in
// cancelled, Done closes, nothing reaches the caller afterwards, and the
// engine is told the call ended (R8).
func TestCallFlow_CancellationEndsTheCallAtEveryStage(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name  string
		opts  harnessOpts
		ready func(*callFlow) bool
	}{
		{"listening", harnessOpts{}, func(*callFlow) bool { return true }},
		{
			"recognising",
			harnessOpts{segmentGap: 2 * time.Second},
			func(c *callFlow) bool { return c.stt.opened.Load() > 0 },
		},
		{
			"generating",
			harnessOpts{tokenGap: 2 * time.Second},
			func(c *callFlow) bool { return c.gen.started.Load() > 0 },
		},
		{
			"speaking",
			// Forty frames at 50ms each: the first frame out is well before the last.
			harnessOpts{tokens: []string{"one", " two", " three", " four"}, tokenGap: 100 * time.Millisecond, sinkDelay: 50 * time.Millisecond, framesPerChunk: 40},
			func(c *callFlow) bool { return c.out.count() > 0 },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newCallFlow(t, c.opts, newTurnsIntel([2]int{1, 3}))
			f.answer(t)
			f.start(t)
			if c.name != "listening" {
				f.feed(t, 3)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !c.ready(f) {
				if time.Now().After(deadline) {
					t.Fatalf("never reached the %s stage", c.name)
				}
				time.Sleep(time.Millisecond)
			}

			if err := f.pipeline.Cancel(ReasonCancelled); err != nil {
				t.Fatalf("Cancel: %v", err)
			}
			select {
			case <-f.pipeline.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("Done did not close after Cancel")
			}
			if f.fsm.State() != StateCancelled || !f.fsm.Terminal() {
				t.Errorf("after Cancel the session is in %s, want cancelled (terminal)", f.fsm.State())
			}
			if c.name == "speaking" {
				// The case is only meaningful if the session was still speaking.
				h := f.fsm.History()
				if last := h[len(h)-1]; last.From != StateSpeaking && last.From != StateSynthesizing {
					t.Errorf("cancelled from %s, not while speaking", last.From)
				}
			}
			before := f.out.count()
			time.Sleep(150 * time.Millisecond)
			if after := f.out.count(); after != before {
				t.Errorf("%d frames reached the caller after cancellation", after-before)
			}
			wantStep(t, "call ended", f.driver.CallerHungUp(), conversation.ActionEnd, conversation.StateEnded)
			assertDeclaredHistory(t, f.fsm)
		})
	}
}
