package voicesession

import (
	"context"
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// These drive the actor's handlers directly, on the test goroutine standing in
// for the actor, with the real engine and no pipeline running: the ordering
// rules are checked without any timing.

func utteranceReq(turn voice.TurnID) *planRequest {
	return &planRequest{
		event: conversation.Event{
			Kind: conversation.EventUtterance, Party: conversation.PartyCaller,
			Utterance: conversation.Utterance{Text: "test placeholder question", ASRConfidence: 0.9},
		},
		turn: turn, reply: make(chan planReply, 1),
	}
}

func conversingSession(t *testing.T) *call {
	t.Helper()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}})
	for _, k := range []conversation.EventKind{conversation.EventStart, conversation.EventGreetingComplete} {
		if _, err := c.conv.Handle(conversation.Event{Kind: k}); err != nil {
			t.Fatalf("engine %v: %v", k, err)
		}
	}
	c.s.phase = phaseConversing
	return c
}

// THE TURN-CLOSURE GATE. A caller's next utterance that arrives before the
// previous turn is closed waits; delivered at once, the engine (still speaking)
// would have dropped it as an overlap.
func TestGate_HoldsTheNextUtteranceUntilTheTurnCloses(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	s := c.s

	first, second := utteranceReq("t1"), utteranceReq("t2")
	s.onPlan(first)
	if r := <-first.reply; r.err != nil || r.plan.Action != conversation.ActionRespond {
		t.Fatalf("first utterance planned %v (%v)", r.plan.Action, r.err)
	}
	if s.open == nil || c.conv.State() != conversation.StateSpeaking {
		t.Fatalf("after a respond plan: open=%v engine=%s", s.open, c.conv.State())
	}

	s.onPlan(second)
	select {
	case r := <-second.reply:
		t.Fatalf("an utterance was delivered over an open turn: %+v", r)
	default:
	}
	if len(s.held) != 1 {
		t.Fatalf("%d utterances held, want 1", len(s.held))
	}

	// A late report for some other turn does not open the gate.
	s.onTurn(voice.TurnReport{Turn: "t0", Outcome: voice.OutcomeInterrupted, Planned: true})
	if len(s.held) != 1 {
		t.Fatal("a report for another turn released the gate")
	}

	// The open turn's report closes it (R3), and the held utterance goes
	// through, in that order.
	s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeCompleted, Reason: voice.ReasonOK, Planned: true})
	r := <-second.reply
	if r.err != nil || r.plan.Action != conversation.ActionRespond {
		t.Fatalf("the held utterance was planned %v (%v), want respond", r.plan.Action, r.err)
	}
	trace := c.engineStates()
	want := []conversation.State{
		conversation.StateGreeting, conversation.StateListening,
		conversation.StateThinking, conversation.StateSpeaking, conversation.StateListening,
		conversation.StateThinking, conversation.StateSpeaking,
	}
	if len(trace) != len(want) {
		t.Fatalf("engine path %v, want %v", trace, want)
	}
	for i := range want {
		if trace[i] != want[i] {
			t.Fatalf("engine path %v, want %v", trace, want)
		}
	}
}

// A barge-in closes the open turn too (R4), from the state event or from the
// interrupted report, whichever comes first — and only once.
func TestGate_ABargeInClosesTheTurnOnce(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	s := c.s
	s.onPlan(utteranceReq("t1"))
	held := utteranceReq("t2")
	s.onPlan(held)

	s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeInterrupted, Planned: true})
	// The barge-in's state event names t1; it arrives after t2 has opened.
	s.onState(voice.StateSpeaking, voice.StateInterrupted, "t1")
	if r := <-held.reply; r.err != nil {
		t.Fatalf("the barge-in speech was refused: %v", r.err)
	}
	interrupts := 0
	for _, st := range c.engineStates() {
		if st == conversation.StateInterrupted {
			interrupts++
		}
	}
	if interrupts != 1 || s.summary.BargeIns != 1 {
		t.Errorf("the engine was told of %d barge-ins (summary %d), want 1", interrupts, s.summary.BargeIns)
	}
}

// A turn that stopped waiting for its plan never reaches the engine: the
// pipeline has already failed it.
func TestGate_AnAbandonedRequestNeverReachesTheEngine(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	req := utteranceReq("t1")
	req.state.Store(planAbandoned)
	c.s.onPlan(req)
	if c.conv.State() != conversation.StateListening || c.s.open != nil || c.s.summary.Utterances != 0 {
		t.Fatalf("an abandoned request reached the engine (engine %s)", c.conv.State())
	}
}

// A full mailbox (the state hook can never wait) ends the call safely.
func TestGate_AFullMailboxEndsTheCallSafely(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}})
	c.s.mailbox = make(chan event, 1)
	c.s.post(evChunk{})
	c.s.post(evChunk{}) // no room: overflow
	c.run(context.Background(), t)
	sum := c.ended(t)
	if sum.EndReason != EndCrashed {
		t.Fatalf("summary %+v, want crashed", sum)
	}
	if c.leg.released.Load() == 0 {
		t.Error("the leg was not released")
	}
}

// The state event alone (no report yet) closes the turn it names.
func TestGate_TheStateEventClosesTheTurnItNames(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	s := c.s
	s.onPlan(utteranceReq("t1"))
	s.onState(voice.StateSpeaking, voice.StateInterrupted, "t9")
	if s.open == nil {
		t.Fatal("an interruption naming another turn closed the open one")
	}
	s.onState(voice.StateSpeaking, voice.StateInterrupted, "t1")
	if s.open != nil || s.summary.BargeIns != 1 || c.conv.State() != conversation.StateListening {
		t.Fatalf("after the barge-in: open=%v barge-ins=%d engine=%s", s.open, s.summary.BargeIns, c.conv.State())
	}
	// The late report for it changes nothing.
	s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeInterrupted, Planned: true})
	if s.summary.BargeIns != 1 {
		t.Errorf("the late report counted a second barge-in")
	}
}

// An engine left waiting (a plan to hold) is returned to the caller, not left
// deaf to every later utterance.
func TestGate_AnEngineLeftWaitingIsReturnedToTheCaller(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.snapshot()
	if _, err := c.conv.Handle(conversation.Event{Kind: conversation.EventSilence}); err != nil {
		t.Fatalf("silence: %v", err)
	}
	if c.conv.State() != conversation.StateWaiting {
		t.Fatalf("set-up: the engine is in %s, want waiting", c.conv.State())
	}
	c.s.settle()
	if !c.conv.State().IsAwaiting() {
		t.Fatalf("after settle the engine is in %s, want an awaiting state", c.conv.State())
	}
}

// Inactivity is never sent to the engine from a state that does not declare it
// (G3): the call ends without it.
func TestGate_InactivityRespectsTheEnginesState(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	if _, err := c.conv.Handle(conversation.Event{Kind: conversation.EventSilence}); err != nil {
		t.Fatalf("silence: %v", err)
	}
	c.s.endForInactivity()
	if hasState(c.engineStates(), conversation.StateTimeout) {
		t.Error("the engine's timeout was sent from waiting")
	}
	if c.s.phase != phaseEnded || c.s.summary.EndReason != EndInactivity {
		t.Errorf("phase %v, end reason %q", c.s.phase, c.s.summary.EndReason)
	}
}

// The closure backstop closes a turn whose report never came.
func TestGate_TheBackstopClosesATurnWithNoReport(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	s := c.s
	s.onPlan(utteranceReq("t1"))
	held := utteranceReq("t2")
	s.onPlan(held)
	s.onClosure(s.closure.seq)
	if s.summary.ClosureTimeouts != 1 {
		t.Fatalf("closure timeouts %d, want 1", s.summary.ClosureTimeouts)
	}
	if r := <-held.reply; r.err != nil {
		t.Fatalf("the held utterance was refused after the backstop: %v", r.err)
	}
	// t1 closed, so t2 went through and is now the open turn.
	if s.open == nil || s.open.turn != "t2" {
		t.Fatalf("after the backstop the open turn is %+v, want t2", s.open)
	}
}
