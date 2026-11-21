package voicesession

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// The orchestrator's edge paths: configuration, refusals, timeouts and the
// ways a call ends early.

// ---- configuration ----------------------------------------------------------

func TestEdges_NewRefusesAnIncompleteOrConflictingConfig(t *testing.T) {
	t.Parallel()
	ok := newCall(t, callOpts{})
	good := ok.s.cfg

	cases := []struct {
		name string
		edit func(*Config)
	}{
		{"no leg", func(c *Config) { c.Leg = nil }},
		{"no conversation", func(c *Config) { c.Conversation = nil }},
		{"a started conversation", func(c *Config) {
			_, _ = c.Conversation.Handle(conversation.Event{Kind: conversation.EventStart})
		}},
		{"a planner of its own", func(c *Config) { c.Pipeline.Planner = ok.s }},
	}
	for _, tc := range cases {
		cfg := good
		cfg.Pipeline.Planner, cfg.Pipeline.Observer, cfg.Pipeline.Output = nil, nil, nil
		cfg.Pipeline.FSM, cfg.Pipeline.History = nil, nil
		if tc.name == "a started conversation" {
			cfg.Conversation = newCall(t, callOpts{}).conv
		}
		tc.edit(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: New accepted it", tc.name)
		}
	}
}

func TestEdges_ASessionRunsOnce(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}})
	c.run(context.Background(), t)
	c.leg.hangUp()
	c.ended(t)
	if _, err := c.s.Run(context.Background()); err == nil {
		t.Fatal("a session ran twice")
	}
}

// ---- the announcement failing -----------------------------------------------

// The announcement could not be heard (the voice died): the call is not
// screened.
func TestEdges_AnAnnouncementThatFailsEndsTheCall(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}, ttsFaults: map[int]string{0: "crash"}})
	c.run(context.Background(), t)
	c.leg.answer()
	sum := c.ended(t)
	if sum.EndReason != EndAnnouncementFailed {
		t.Fatalf("summary %+v, want announcement_failed", sum)
	}
}

// No voice at all: the announcement cannot even start.
func TestEdges_NoVoiceMeansNoScreening(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}, noTTS: true})
	c.run(context.Background(), t)
	c.leg.answer()
	sum := c.ended(t)
	if sum.EndReason != EndAnnouncementFailed || len(sum.Spoken) != 0 {
		t.Fatalf("summary %+v, want announcement_failed with nothing said", sum)
	}
}

// ---- the planner port -------------------------------------------------------

// A turn whose plan does not come in time fails; the call goes on.
func TestEdges_APlanThatDoesNotComeInTime(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{})
	c.s.cfg.PlanTimeout = 20 * time.Millisecond // nothing consumes the mailbox
	if _, err := c.s.Handle(conversation.Event{Kind: conversation.EventUtterance}); !errors.Is(err, ErrPlanTimeout) {
		t.Fatalf("Handle: %v, want ErrPlanTimeout", err)
	}
	// The abandoned request is still queued; delivered later, it never
	// reaches the engine.
	ev := <-c.s.mailbox
	c.s.phase = phaseConversing
	c.s.handle(ev)
	if c.conv.State() != conversation.StateIdle || c.s.summary.Utterances != 0 {
		t.Fatalf("an abandoned request reached the engine (%s)", c.conv.State())
	}
}

// After the call, a turn asking for a plan is told so at once.
func TestEdges_APlanAskedForAfterTheCall(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{})
	c.s.mailbox = make(chan event) // no room: only the end can answer
	close(c.s.done)
	if _, err := c.s.Handle(conversation.Event{Kind: conversation.EventUtterance}); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("Handle after the end: %v, want ErrSessionEnded", err)
	}
}

// While the call is ending, a held or new utterance is refused, not delivered.
func TestEdges_UtterancesWhileEndingAreRefused(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.phase = phaseEnding
	req := utteranceReq("t1")
	c.s.onPlan(req)
	if r := <-req.reply; !errors.Is(r.err, ErrSessionEnded) {
		t.Fatalf("an utterance while ending got %+v, want ErrSessionEnded", r)
	}
}

// An utterance the engine refuses (it has already ended) ends the call.
func TestEdges_AnEngineThatRefusesEndsTheCall(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	if _, err := c.conv.Handle(conversation.Event{Kind: conversation.EventHangup}); err != nil {
		t.Fatalf("set-up: %v", err)
	}
	req := utteranceReq("t1")
	c.s.onPlan(req)
	if r := <-req.reply; r.err == nil {
		t.Fatal("the ended engine accepted an utterance")
	}
	if c.s.phase != phaseEnded || c.s.summary.EndReason != EndConversation {
		t.Errorf("phase %v, end reason %q, want ended (conversation_ended)", c.s.phase, c.s.summary.EndReason)
	}
}

// ---- turn reports for turns the engine never planned -------------------------

func TestEdges_UnplannedFailuresAreCountedApart(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeFailed, Stage: voice.StageRecognise})
	c.s.onTurn(voice.TurnReport{Turn: "t2", Outcome: voice.OutcomeFailed, Stage: voice.StagePlan})
	if c.s.summary.RecognitionFaults != 1 || c.s.summary.LostTurns != 1 {
		t.Errorf("summary %+v, want one recognition fault and one lost turn", c.s.summary)
	}
	if c.conv.State() != conversation.StateListening {
		t.Errorf("an unplanned failure moved the engine to %s", c.conv.State())
	}
}

// With no approved repeat request, a clarification closes unspoken (G4).
func TestEdges_AClarificationWithNoApprovedWordingClosesUnspoken(t *testing.T) {
	t.Parallel()
	c := conversingSession(t) // the announcement only
	req := utteranceReq("t1")
	req.event.Utterance.ASRConfidence = 0.1
	c.s.onPlan(req)
	if r := <-req.reply; r.plan.Action != conversation.ActionClarify {
		t.Fatalf("set-up: planned %v", r.plan.Action)
	}
	c.s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeCompleted, Reason: voice.ReasonNoResponse, Planned: true})
	if c.s.open != nil || c.s.summary.Prompts != 0 || c.conv.State() != conversation.StateListening {
		t.Fatalf("open=%v prompts=%d engine=%s: want the turn closed, unspoken", c.s.open, c.s.summary.Prompts, c.conv.State())
	}
}

// A denied answer closes like any other.
func TestEdges_ADeniedAnswerCloses(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.onPlan(utteranceReq("t1"))
	c.s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeDenied, Planned: true})
	if c.s.open != nil || c.conv.State() != conversation.StateListening {
		t.Fatalf("open=%v engine=%s", c.s.open, c.conv.State())
	}
}

// ---- the closure backstop's other duties -------------------------------------

// A terminal plan whose report never comes still ends the call.
func TestEdges_TheBackstopEndsATerminalTurn(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.terminal = &terminalTurn{turn: "t1", reason: EndEscalated}
	c.s.armClosure()
	c.s.onClosure(c.s.closure.seq)
	if c.s.phase != phaseEnded || c.s.summary.EndReason != EndEscalated {
		t.Fatalf("phase %v, end reason %q, want ended (escalated)", c.s.phase, c.s.summary.EndReason)
	}
}

// A farewell that never reports still lets the call end.
func TestEdges_TheBackstopFinishesAFarewell(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.phase = phaseEnding
	c.s.summary.EndReason = EndInactivity
	c.s.armClosure()
	c.s.onClosure(c.s.closure.seq)
	if c.s.phase != phaseEnded {
		t.Fatalf("phase %v, want ended", c.s.phase)
	}
	// A stale backstop does nothing.
	c.s.onClosure(c.s.closure.seq + 100)
	if c.s.phase != phaseEnded || c.s.summary.EndReason != EndInactivity {
		t.Errorf("a stale backstop changed the ended call: phase %v, reason %q", c.s.phase, c.s.summary.EndReason)
	}
}

// An event of a type the actor does not know is a defect: the call ends
// safely rather than leave a waiter hanging.
func TestEdges_AnUnknownEventEndsTheCallSafely(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.handle("not an event")
	if c.s.phase != phaseEnded || c.s.summary.EndReason != EndCrashed {
		t.Fatalf("phase %v, reason %q, want ended (crashed)", c.s.phase, c.s.summary.EndReason)
	}
}

// A failed answer whose leg has already hung up is the hang-up, not a fault.
func TestEdges_AFailureOnAHungUpLegIsTheHangUp(t *testing.T) {
	t.Parallel()
	c := conversingSession(t)
	c.s.onPlan(utteranceReq("t1"))
	c.leg.hangUp()
	c.s.onTurn(voice.TurnReport{Turn: "t1", Outcome: voice.OutcomeFailed, Stage: voice.StageAudioOut, Planned: true})
	if c.s.summary.Faults != 0 || c.s.summary.EndReason != EndCallEnded || len(c.s.summary.Spoken) != 0 {
		t.Fatalf("summary %+v, want call_ended, no fault, nothing said", c.s.summary)
	}
}

// A negative budget means none: the first failure ends the call.
func TestEdges_ANegativeFaultBudgetMeansNone(t *testing.T) {
	t.Parallel()
	cfg := Config{FaultBudget: -1}
	applyDefaults(&cfg)
	if cfg.FaultBudget != 0 {
		t.Fatalf("FaultBudget -1 became %d, want 0", cfg.FaultBudget)
	}
	cfg = Config{}
	applyDefaults(&cfg)
	if cfg.FaultBudget != defaultFaultBudget {
		t.Fatalf("FaultBudget 0 became %d, want the default", cfg.FaultBudget)
	}
}

func TestEdges_EndReasons(t *testing.T) {
	t.Parallel()
	for state, want := range map[conversation.State]string{
		conversation.StateEscalated:   EndEscalated,
		conversation.StateTransferred: EndTransferred,
		conversation.StateEnded:       EndConversation,
		conversation.StateTimeout:     EndConversation,
	} {
		if got := endReasonFor(state); got != want {
			t.Errorf("endReasonFor(%s) = %q, want %q", state, got, want)
		}
	}
}
