package voice

import (
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-4: conversation continuity and the clarification loop
// ---------------------------------------------------------------------------
//
// Through the real pipeline and the real engine. What the engine itself keeps
// between turns today is one context entry: the last accepted intent, in the
// conversation scope. A context window with many entries, its trimming and its
// expiry are therefore not reachable through call events; they stay covered by
// the conversation module's own tests, and are listed as a limitation.

// unclearSegments is a recognised utterance the recogniser scored low: noise to
// the engine (under MinASRConfidence).
func unclearSegments() []speech.TranscriptSegment {
	return finalSegments("mm hmm the uh", 0.1)
}

// One conversation answers four turns and never restarts: every turn is
// answered, the conversation's context holds the accepted intent after each,
// and it never falls back to idle or the greeting. This does NOT prove that
// context is carried from turn to turn: the engine rewrites last_intent on
// every utterance, and it is the only entry reachable through call events.
func TestCallFlow_OneConversationAnswersManyTurns(t *testing.T) {
	t.Parallel()
	const turns = 4
	var script [][2]int
	for i := 0; i < turns; i++ {
		script = append(script, [2]int{1 + 10*i, 3 + 10*i})
	}
	c := newCallFlow(t, harnessOpts{}, newTurnsIntel(script...))
	c.answer(t)
	c.start(t)

	for turn := 1; turn <= turns; turn++ {
		feed := 10
		if turn == 1 {
			feed = 3
		}
		c.feed(t, feed)
		r := c.turns.nextReport(t, 15*time.Second)
		if r.Outcome != OutcomeCompleted {
			t.Fatalf("turn %d ended %s, want completed", turn, r.Outcome)
		}
		c.driver.AfterReport(r)

		c.driver.mu.Lock()
		entry, ok := c.driver.conv.Context().Get(conversation.ScopeConversation, "last_intent")
		c.driver.mu.Unlock()
		if !ok || entry.Value != "check_balance" {
			t.Fatalf("after turn %d the conversation context holds %+v (found %v), want last_intent check_balance", turn, entry, ok)
		}
	}

	us := c.utterances()
	if len(us) != turns {
		t.Fatalf("the engine received %d utterances, want %d", len(us), turns)
	}
	for i := range us {
		s := &us[i]
		if s.Plan.Action != conversation.ActionRespond || s.Plan.Intent != "check_balance" {
			t.Errorf("turn %d: planned %v for %q, want respond for check_balance", i+1, s.Plan.Action, s.Plan.Intent)
		}
	}
	steps := c.driver.steps()
	for i := range steps {
		s := &steps[i]
		if s.State == conversation.StateIdle || (s.State == conversation.StateGreeting && s.Kind != conversation.EventStart) {
			t.Errorf("the conversation fell back to %v on %v", s.State, s.Kind)
		}
	}
	if c.tts.streamCount() != turns {
		t.Errorf("%d answers were synthesised, want %d", c.tts.streamCount(), turns)
	}
}

// The clarification loop, end to end: an unclear caller gets a first
// clarification, then a final one, and on the third unclear turn the engine
// escalates (noise_unrecoverable), a terminal state. The pipeline
// ends each of those turns without failing it; what to do with an escalated
// call (transfer, polite end) is the orchestrator's, and open (G4).
func TestCallFlow_ClarificationLoopEscalatesAfterItsBudget(t *testing.T) {
	t.Parallel()
	c := newCallFlow(t, harnessOpts{segments: unclearSegments()},
		newTurnsIntel([2]int{1, 3}, [2]int{11, 13}, [2]int{21, 23}))
	c.answer(t)
	c.start(t)

	want := []struct {
		action conversation.Action
		reason string
		round  int
		final  bool
	}{
		{conversation.ActionClarify, "noise_repeat", 1, false},
		{conversation.ActionClarify, "noise_repeat", 2, true},
		{conversation.ActionEscalate, "noise_unrecoverable", 0, false},
	}
	for turn := 1; turn <= len(want); turn++ {
		feed := 10
		if turn == 1 {
			feed = 3
		}
		c.feed(t, feed)
		r := c.turns.nextReport(t, 15*time.Second)
		if r.Outcome == OutcomeFailed || r.Outcome == OutcomeCancelled {
			t.Fatalf("turn %d ended %s: a clarification is not a failure", turn, r.Outcome)
		}
		us := c.utterances()
		got, w := us[len(us)-1].Plan, want[turn-1]
		if got.Action != w.action || got.Reason != w.reason ||
			got.Clarification.Round != w.round || got.Clarification.Final != w.final {
			t.Fatalf("turn %d: planned %v %q round %d final %v; want %v %q round %d final %v",
				turn, got.Action, got.Reason, got.Clarification.Round, got.Clarification.Final,
				w.action, w.reason, w.round, w.final)
		}
		if turn < len(want) {
			c.driver.AfterReport(r) // the clarification "was spoken" (R3; G4)
		}
	}
	if s := c.driver.state(); s != conversation.StateEscalated {
		t.Errorf("after the clarification budget the conversation is in %v, want escalated", s)
	}
	if c.fsm.Terminal() {
		t.Errorf("the pipeline ended the session itself (state %s); ending an escalated call is the orchestrator's", c.fsm.State())
	}
}

// A clarification, then a clear answer: the engine takes the caller's second
// attempt as the request it is, and the caller is answered.
func TestCallFlow_ClarificationThenAClearRequestIsAnswered(t *testing.T) {
	t.Parallel()
	// The first recognition is unclear, every later one clear: the same
	// first-call routing the failure scenarios use, with no fault.
	unclear := &recordingSTT{id: speech.ProviderID("stt-test"), afterAudio: true, segments: unclearSegments()}
	c, _ := newFaultedCallFlow(t, faultCase{stt: unclear})
	c.answer(t)
	c.start(t)

	c.feed(t, 3)
	r := c.turns.nextReport(t, 15*time.Second)
	us := c.utterances()
	if len(us) != 1 || us[0].Plan.Action != conversation.ActionClarify {
		t.Fatalf("the unclear first attempt was planned %+v, want a clarification", us)
	}
	c.driver.AfterReport(r) // the clarification "was spoken" (R3; G4)

	c.feed(t, 10)
	if out := c.turns.next(t, 15*time.Second); out != OutcomeCompleted {
		t.Fatalf("the clear second attempt ended %s, want completed", out)
	}
	us = c.utterances()
	if last := us[len(us)-1]; last.Plan.Action != conversation.ActionRespond || last.Plan.Intent != "check_balance" {
		t.Fatalf("the clear second attempt was planned %v for %q, want respond for check_balance",
			last.Plan.Action, last.Plan.Intent)
	}
	if c.tts.streamCount() < 1 || c.out.count() == 0 {
		t.Error("the caller was not answered after the clarification")
	}
	assertDeclaredHistory(t, c.fsm)
}
