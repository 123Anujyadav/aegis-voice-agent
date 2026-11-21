package voicesession

import (
	"context"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// startedCall is a call past its announcement, the engine listening.
func startedCall(t *testing.T, o callOpts) *call {
	t.Helper()
	if o.prompts == nil {
		o.prompts = testPrompts{PromptAnnouncement: true}
	}
	c := newCall(t, o)
	c.run(context.Background(), t)
	c.leg.answer()
	waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })
	c.listening(t)
	return c
}

// ---- barge-in (R4) ----------------------------------------------------------

// The caller talks over an answer: the engine is told (R4), and the caller's
// barge-in speech is the next turn, answered.
func TestSession_BargeInOnAnAnswer(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{ttsFrames: 60, ttsGap: 2 * time.Millisecond})
	baseline := c.leg.out.n.Load()

	c.says(t)
	waitFor(t, "the answer to be heard", func() bool { return c.leg.out.n.Load() > baseline })
	c.intel.script(actBarge, actEnd)
	c.leg.feed(t, 2)

	waitFor(t, "the barge-in speech to be answered", func() bool { return len(c.gen.asked()) == 2 })
	waitFor(t, "the second turn to close", func() bool {
		return c.conv.State() == conversation.StateListening && c.s.fsm.State() == voice.StateListening
	})
	c.leg.hangUp()
	sum := c.ended(t)
	if sum.BargeIns != 1 || sum.Utterances != 2 {
		t.Errorf("summary %+v, want 1 barge-in and 2 utterances", sum)
	}
	if !hasState(c.engineStates(), conversation.StateInterrupted) {
		t.Error("the engine was never told of the barge-in")
	}
	// An interrupted answer is not context: only the second exchange.
	if sum.Answered != 1 {
		t.Errorf("%d answered exchanges kept, want 1 (the interrupted one is not context)", sum.Answered)
	}
}

// The caller talks over a prompt of the session's own: the engine, which never
// knew of the prompt, is not told, and keeps listening.
func TestSession_BargeInOnAPromptIsNotTheEngines(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{
		prompts:   testPrompts{PromptAnnouncement: true, PromptOpening: true},
		ttsFrames: 60, ttsGap: 2 * time.Millisecond,
	})
	c.run(context.Background(), t)
	c.leg.answer()
	// The announcement is 60 frames; the opening question follows.
	waitFor(t, "the opening question to be heard", func() bool { return c.leg.out.n.Load() > 60 })
	c.intel.script(actBarge, actEnd)
	c.leg.feed(t, 2)
	waitFor(t, "the caller's words to be answered", func() bool { return len(c.gen.asked()) == 1 })

	c.leg.hangUp()
	sum := c.ended(t)
	if sum.BargeIns != 0 {
		t.Errorf("the engine was told of %d barge-ins on a prompt it never planned", sum.BargeIns)
	}
	if hasState(c.engineStates(), conversation.StateInterrupted) {
		t.Error("the engine passed through interrupted for a prompt it never planned")
	}
}

// ---- silence and inactivity (G6) --------------------------------------------

// A silent caller is prompted, then the call ends for inactivity. The engine
// is never told of silence: it stays listening until the call-level timeout.
func TestSession_SilenceRepromptsThenEnds(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{
		prompts: allPrompts(), silence: SilencePolicy{Window: 150 * time.Millisecond, Reprompts: 2},
	})
	sum := c.ended(t)
	if sum.EndReason != EndInactivity {
		t.Fatalf("summary %+v, want inactivity", sum)
	}
	// announcement, opening, two reprompts, the silence ending.
	if sum.Prompts != 5 {
		t.Errorf("%d prompts spoken, want 5", sum.Prompts)
	}
	states := c.engineStates()
	if hasState(states, conversation.StateWaiting) {
		t.Error("the engine was told of silence (G6)")
	}
	if states[len(states)-1] != conversation.StateTimeout {
		t.Errorf("the engine ended in %s, want timeout", states[len(states)-1])
	}
}

// With no silence wording approved, the session still ends a silent call, and
// says nothing it was not given.
func TestSession_SilenceWithoutApprovedWording(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{silence: SilencePolicy{Window: 100 * time.Millisecond, Reprompts: 1}})
	sum := c.ended(t)
	if sum.EndReason != EndInactivity || sum.Prompts != 1 {
		t.Errorf("summary %+v, want inactivity having said only the announcement", sum)
	}
}

// A caller who speaks resets the silence count.
func TestSession_SpeakingResetsTheSilenceCount(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{silence: SilencePolicy{Window: 300 * time.Millisecond, Reprompts: 0}})
	c.says(t)
	waitFor(t, "the answer", func() bool { return len(c.gen.asked()) == 1 })
	sum := c.ended(t)
	if sum.EndReason != EndInactivity || sum.Utterances != 1 || sum.Answered != 1 {
		t.Errorf("summary %+v, want an answered turn, then inactivity", sum)
	}
}

// ---- faults (G8) and timeouts (G3) ------------------------------------------

// A failed answer: the engine is told (R7) and recovered with its own
// Recover(), and the next turn is answered.
func TestSession_AFailedAnswerIsRecovered(t *testing.T) {
	t.Parallel()
	// Stream 0 is the announcement; stream 1, the first answer, crashes.
	c := startedCall(t, callOpts{ttsFaults: map[int]string{1: "crash"}})
	c.says(t)
	waitFor(t, "the engine to recover", func() bool {
		return hasState(c.engineStates(), conversation.StateRecovery) && c.conv.State() == conversation.StateListening
	})
	c.listening(t)
	c.says(t)
	waitFor(t, "the next turn to be answered", func() bool { return len(c.gen.asked()) == 2 })
	waitFor(t, "the turn to close", func() bool {
		return c.conv.State() == conversation.StateListening && c.s.fsm.State() == voice.StateListening
	})
	c.leg.hangUp()
	sum := c.ended(t)
	if sum.Faults != 1 || sum.Answered != 1 || sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want 1 fault recovered, then 1 answered", sum)
	}
	if !hasState(c.engineStates(), conversation.StateError) {
		t.Error("the engine was never told of the fault (R7)")
	}
}

// Faults beyond the budget end the call.
func TestSession_TheFaultBudgetEndsTheCall(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{faultBudget: 1, ttsFaults: map[int]string{1: "crash", 2: "crash"}})
	for i := 0; i < 2; i++ {
		c.listening(t)
		waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })
		c.says(t)
		waitFor(t, "the fault", func() bool { return c.s.Pipeline().Err() != nil && len(c.gen.asked()) == i+1 })
	}
	sum := c.ended(t)
	if sum.EndReason != EndFaultBudget || sum.Faults != 2 {
		t.Errorf("summary %+v, want fault_budget after 2 faults", sum)
	}
}

// A timed-out answer closes like any other (G3): the call goes on, and the
// engine's timeout is not used for it.
func TestSession_ATimedOutAnswerDoesNotEndTheCall(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{ttsFaults: map[int]string{1: "hang"}, turnTimeout: 400 * time.Millisecond})
	c.says(t)
	waitFor(t, "the timed-out turn to close", func() bool {
		return len(c.gen.asked()) == 1 && c.conv.State() == conversation.StateListening &&
			c.s.fsm.State() == voice.StateListening
	})
	c.says(t)
	waitFor(t, "the next turn", func() bool { return len(c.gen.asked()) == 2 })
	c.leg.hangUp()
	sum := c.ended(t)
	if sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want the call to have gone on", sum)
	}
	if hasState(c.engineStates()[:len(c.engineStates())-1], conversation.StateTimeout) {
		t.Error("a turn timeout was sent to the engine as a call timeout (G3)")
	}
}

// ---- clarification and an ending plan ---------------------------------------

// Unclear speech: the engine clarifies, the session says the approved repeat
// request on its behalf, and after the clarification budget the engine
// escalates, which ends the call.
func TestSession_ClarificationThenEscalation(t *testing.T) {
	t.Parallel()
	c := startedCall(t, callOpts{
		prompts: testPrompts{PromptAnnouncement: true, PromptClarifyNoise: true},
		stt:     []heard{{text: "test placeholder mumble", conf: 0.1}},
	})
	for i := 0; i < 4 && !c.conv.State().IsTerminal(); i++ {
		c.listening(t)
		c.says(t)
		waitFor(t, "the attempt to be recognised", func() bool { return c.stt.openedCount() == i+1 })
		waitFor(t, "the attempt to settle", func() bool {
			st := c.conv.State()
			return st.IsTerminal() || (st == conversation.StateListening && c.s.fsm.State() == voice.StateListening)
		})
	}
	sum := c.ended(t)
	if sum.EndReason != EndEscalated {
		t.Fatalf("summary %+v, want escalated", sum)
	}
	if sum.Prompts < 2 {
		t.Errorf("%d prompts spoken, want the announcement and at least one repeat request", sum.Prompts)
	}
	if len(c.gen.asked()) != 0 {
		t.Error("unclear speech reached the model")
	}
}

// ---- isolation ----------------------------------------------------------------

// Two calls never share context.
func TestSession_CallsDoNotShareContext(t *testing.T) {
	t.Parallel()
	first := startedCall(t, callOpts{})
	first.says(t)
	waitFor(t, "the first call's answer", func() bool { return len(first.s.historyMessages()) == 2 })

	second := startedCall(t, callOpts{})
	second.says(t)
	waitFor(t, "the second call's answer", func() bool { return len(second.gen.asked()) == 1 })
	if n := len(second.gen.asked()[0].Messages); n != 1 {
		t.Errorf("a new call's first turn sent %d messages: it saw another call's context", n)
	}
}
