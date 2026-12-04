package voicesession

import (
	"context"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---- lifecycle --------------------------------------------------------------

// No approved announcement, no screening: the call ends at once, nothing is
// improvised, and everything is released.
func TestSession_NoApprovedAnnouncementMeansNoScreening(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{}) // no prompts at all
	c.run(context.Background(), t)
	c.leg.answer()

	sum := c.ended(t)
	if sum.EndReason != EndNoAnnouncement || sum.Prompts != 0 {
		t.Fatalf("summary %+v, want %s with nothing spoken", sum, EndNoAnnouncement)
	}
	if c.leg.out.n.Load() != 0 {
		t.Error("audio reached the caller with no approved announcement")
	}
	if c.leg.released.Load() == 0 {
		t.Error("the leg was not released")
	}
	// Nothing started: the engine never left idle, and the pipeline was
	// never started (so it has no goroutines to wait for).
	if c.conv.State() != conversation.StateIdle && !c.conv.State().IsTerminal() {
		t.Errorf("the engine was left in %s", c.conv.State())
	}
	if c.s.pipeLive {
		t.Error("the pipeline was started for an unscreened call")
	}
	<-c.s.Done()
}

// A greeted call, two answered turns with the first carried into the second,
// then a hang-up: the whole lifecycle in the engine's own order.
func TestSession_AWholeCall(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}})
	c.run(context.Background(), t)
	c.leg.answer()

	for turn := 1; turn <= 2; turn++ {
		waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })
		c.listening(t)
		c.says(t)
		waitFor(t, "the turn to be answered", func() bool { return len(c.gen.asked()) == turn })
		waitFor(t, "the turn to close", func() bool {
			return c.conv.State() == conversation.StateListening && c.s.fsm.State() == voice.StateListening
		})
	}

	// The first exchange reached the model on the second turn (History).
	specs := c.gen.asked()
	if n := len(specs[0].Messages); n != 1 {
		t.Errorf("the first turn sent %d messages, want the utterance alone", n)
	}
	second := specs[1].Messages
	if len(second) != 3 || second[0].Role != rt.RoleUser || second[1].Role != rt.RoleAssistant ||
		second[1].Content != "Test placeholder answer." {
		t.Errorf("the second turn sent %+v, want the first exchange then the utterance", second)
	}

	c.leg.hangUp()
	sum := c.ended(t)
	if sum.EndReason != EndCallEnded || sum.Answered != 2 || sum.Utterances != 2 || sum.Prompts != 1 {
		t.Errorf("summary %+v, want call_ended, 2 utterances answered, 1 prompt (the announcement)", sum)
	}

	// The engine's order: greeting, listening, then each turn through
	// speaking back to listening, then ended.
	states := c.engineStates()
	if states[0] != conversation.StateGreeting || states[1] != conversation.StateListening ||
		states[len(states)-1] != conversation.StateEnded {
		t.Errorf("engine path %v", states)
	}
	// Everything is released: leg, pipeline, context.
	if c.leg.released.Load() == 0 {
		t.Error("the leg was not released")
	}
	<-c.s.Pipeline().Done()
	if got := c.s.historyMessages(); got != nil {
		t.Errorf("the context outlived the call: %d messages", len(got))
	}
}

// The announcement cannot be talked over: the caller's barge-in is refused and
// it is heard in full before the engine is told the opening is over.
func TestSession_TheAnnouncementIsHeardInFull(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}, ttsFrames: 40, ttsGap: 2 * time.Millisecond})
	c.run(context.Background(), t)
	c.leg.answer()

	waitFor(t, "the announcement to be heard", func() bool { return c.leg.out.n.Load() > 0 })
	c.intel.script(actBarge)
	c.leg.feed(t, 1)
	waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })

	if c.intel.refused.Load() != 1 {
		t.Errorf("%d barge-ins refused during the announcement, want 1", c.intel.refused.Load())
	}
	if got := c.leg.out.n.Load(); got != 40 {
		t.Errorf("the caller heard %d of 40 frames of the announcement", got)
	}
	if hasState(c.engineStates(), conversation.StateInterrupted) {
		t.Error("the engine was told of an interruption during the announcement")
	}
}

// A run's context ending cancels the call and releases everything.
func TestSession_CancellationReleasesEverything(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	c := newCall(t, callOpts{prompts: testPrompts{PromptAnnouncement: true}})
	c.run(ctx, t)
	c.leg.answer()
	waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })

	cancel()
	sum := c.ended(t)
	if sum.EndReason != EndCancelled {
		t.Errorf("summary %+v, want cancelled", sum)
	}
	if c.leg.released.Load() == 0 || !c.conv.State().IsTerminal() {
		t.Errorf("after cancellation: leg released %d, engine %s", c.leg.released.Load(), c.conv.State())
	}
	select {
	case <-c.s.Pipeline().Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the pipeline did not stop")
	}
	if c.s.Pipeline().Err() != nil {
		t.Errorf("cancellation recorded a fault: %v", c.s.Pipeline().Err())
	}
}

// A hang-up before the call is even answered ends it cleanly.
func TestSession_HangUpBeforeAnswer(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: allPrompts()})
	c.run(context.Background(), t)
	c.leg.hangUp()
	sum := c.ended(t)
	if sum.EndReason != EndCallEnded || sum.Prompts != 0 {
		t.Errorf("summary %+v, want call_ended with nothing said", sum)
	}
}
