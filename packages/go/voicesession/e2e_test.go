package voicesession

import (
	"context"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// End-to-end simulated calls (VA-6): the real orchestrator, voice pipeline and
// conversation engine, over the test-only fake carrier, speaking the
// owner-approved catalogue. The announcement is a TEST PLACEHOLDER: none is
// approved (legal review pending), and nothing here claims a call is recorded.
// ---------------------------------------------------------------------------

const testAnnouncementID = "TEST-ANNOUNCEMENT"

// withTestAnnouncement is the approved catalogue plus a placeholder
// announcement, for tests only.
type withTestAnnouncement struct{ PromptLibrary }

func (w withTestAnnouncement) Prompt(kind PromptKind, attempt int) (Prompt, bool) {
	if kind == PromptAnnouncement {
		return Prompt{ID: testAnnouncementID, Text: "Test placeholder announcement."}, true
	}
	return w.PromptLibrary.Prompt(kind, attempt)
}

// e2eCall answers a call over the fake carrier and waits until the opening
// (the placeholder announcement and OPEN-1) has been said and the caller has
// the floor.
func e2eCall(t *testing.T, o callOpts) *call {
	t.Helper()
	o.carrier = true
	o.prompts = withTestAnnouncement{ApprovedCatalogue()}
	c := newCall(t, o)
	c.run(context.Background(), t)
	c.carrier.answer()
	waitFor(t, "the opening to be said", func() bool {
		return c.tts.openedCount() >= 2 && c.conv.State() == conversation.StateListening &&
			c.s.fsm.State() == voice.StateListening
	})
	return c
}

// callerSays plays one caller utterance over the carrier.
func (c *call) callerSays(t *testing.T) {
	t.Helper()
	c.listening(t)
	c.intel.script(actOnset, actEnd)
	if got := c.carrier.send(2); got != 2 {
		t.Fatalf("the carrier accepted %d of 2 caller frames", got)
	}
}

// settled waits until the engine and the pipeline both give the caller the
// floor again.
func (c *call) settled(t *testing.T) {
	t.Helper()
	waitFor(t, "the turn to settle", func() bool {
		st := c.conv.State()
		return st.IsTerminal() || (st == conversation.StateListening && c.s.fsm.State() == voice.StateListening)
	})
}

func wantSpoken(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("spoken %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("spoken %v, want %v", got, want)
		}
	}
}

// afterTheCall checks the end-of-call guarantees.
func afterTheCall(t *testing.T, c *call) {
	t.Helper()
	if c.carrier.released.Load() == 0 {
		t.Error("the carrier leg was not released")
	}
	if !c.conv.State().IsTerminal() {
		t.Errorf("the engine was left in %s", c.conv.State())
	}
	select {
	case <-c.s.Pipeline().Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the pipeline did not stop")
	}
	if got := c.s.historyMessages(); got != nil {
		t.Errorf("the call's context outlived it: %d messages", len(got))
	}
	if n := c.carrier.out.beforeAnswer.Load(); n != 0 {
		t.Errorf("%d frames of agent audio were offered before the call was answered", n)
	}
}

// ---- the opening and a whole call -----------------------------------------

func TestE2E_OpeningAnswerAndHangUp(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{})
	c.callerSays(t)
	waitFor(t, "the answer", func() bool { return len(c.gen.asked()) == 1 })
	c.settled(t)
	heard := c.carrier.out.heard.Load()
	if heard == 0 {
		t.Fatal("the caller heard nothing")
	}

	c.carrier.hangUp()
	sum := c.ended(t)
	if sum.EndReason != EndCallEnded || sum.Answered != 1 {
		t.Errorf("summary %+v, want call_ended with one answered turn", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
	afterTheCall(t, c)
}

// ---- silence: SIL-1, SIL-2, then SIL-END and the end of the call ----------

func TestE2E_SilencePromptsThenTheCallEnds(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{silence: SilencePolicy{Window: 150 * time.Millisecond, Reprompts: 2}})
	sum := c.ended(t)
	if sum.EndReason != EndInactivity {
		t.Fatalf("summary %+v, want inactivity", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "SIL-1.v1", "SIL-2.v1", "SIL-END.v1")
	afterTheCall(t, c)
}

// ---- clarification: CL-NOISE, then the clear request is answered ----------

func TestE2E_ClarificationThenAnswer(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{stt: []heard{
		{text: "test placeholder mumble", conf: 0.1},
		{text: "test placeholder question", conf: 0.9},
	}})
	c.callerSays(t)
	waitFor(t, "the repeat request", func() bool { return c.tts.openedCount() >= 3 })
	c.settled(t)
	c.callerSays(t)
	waitFor(t, "the answer", func() bool { return len(c.gen.asked()) == 1 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "CL-NOISE.v1")
	if sum.Answered != 1 {
		t.Errorf("summary %+v, want the clear request answered", sum)
	}
	afterTheCall(t, c)
}

// ---- the engine escalates: END-1 and the end of the call ------------------

func TestE2E_EscalationEndsWithGoodbye(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{stt: []heard{{text: "test placeholder mumble", conf: 0.1}}})
	for i := 0; i < 4 && !c.conv.State().IsTerminal(); i++ {
		c.callerSays(t)
		waitFor(t, "the attempt to be recognised", func() bool { return c.stt.openedCount() == i+1 })
		c.settled(t)
	}
	sum := c.ended(t)
	if sum.EndReason != EndEscalated {
		t.Fatalf("summary %+v, want escalated", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "CL-NOISE.v1", "CL-NOISE.v1", "END-1.v1")
	afterTheCall(t, c)
}

// ---- provider failure: AP-1 and recovery, then AP-END at the budget -------

func TestE2E_ProviderFailureApologyAndRecovery(t *testing.T) {
	t.Parallel()
	// Synthesis streams: 0 announcement, 1 OPEN-1, 2 the first answer (fails).
	c := e2eCall(t, callOpts{ttsFaults: map[int]string{2: "crash"}})
	c.callerSays(t)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 4 })
	c.settled(t)
	c.callerSays(t)
	waitFor(t, "the next answer", func() bool { return len(c.gen.asked()) == 2 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1")
	if sum.Faults != 1 || sum.Answered != 1 || sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want one fault recovered, then one answer", sum)
	}
	if !hasState(c.engineStates(), conversation.StateRecovery) {
		t.Error("the engine never recovered (G8)")
	}
	afterTheCall(t, c)
}

func TestE2E_TheFaultBudgetEndsWithAPEND(t *testing.T) {
	t.Parallel()
	// Streams: 0 ann, 1 OPEN-1, then each failed answer is followed by AP-1:
	// 2 fail, 3 AP-1, 4 fail, 5 AP-1, 6 fail (the third: beyond the budget of 2).
	c := e2eCall(t, callOpts{ttsFaults: map[int]string{2: "crash", 4: "crash", 6: "crash"}})
	for i := 0; i < 3; i++ {
		c.callerSays(t)
		waitFor(t, "the failed answer", func() bool { return len(c.gen.asked()) == i+1 })
		if i < 2 {
			waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 4+2*i })
			c.settled(t)
		}
	}
	sum := c.ended(t)
	if sum.EndReason != EndFaultBudget || sum.Faults != 3 {
		t.Fatalf("summary %+v, want fault_budget after three faults", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1", "AP-1.v1", "AP-END.v1")
	afterTheCall(t, c)
}

// ---- interruption ------------------------------------------------------------

func TestE2E_TheCallerInterruptsAnAnswer(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{ttsFrames: 60, ttsGap: 2 * time.Millisecond})
	before := c.carrier.out.heard.Load()
	c.callerSays(t)
	waitFor(t, "the answer to be heard", func() bool { return c.carrier.out.heard.Load() > before })
	c.intel.script(actBarge, actEnd)
	c.carrier.send(2)
	waitFor(t, "the caller's interruption to be answered", func() bool { return len(c.gen.asked()) == 2 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)
	if sum.BargeIns != 1 || sum.Answered != 1 || sum.Faults != 0 {
		t.Errorf("summary %+v, want one barge-in, the interruption answered, no fault", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
	afterTheCall(t, c)
}

// ---- cancellation and hang-up mid-answer, with cleanup ---------------------

func TestE2E_CancellationMidAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	o := callOpts{carrier: true, prompts: withTestAnnouncement{ApprovedCatalogue()}, ttsFrames: 200, ttsGap: 2 * time.Millisecond}
	c := newCall(t, o)
	c.run(ctx, t)
	c.carrier.answer()
	waitFor(t, "the opening", func() bool {
		return c.tts.openedCount() >= 2 && c.conv.State() == conversation.StateListening && c.s.fsm.State() == voice.StateListening
	})
	before := c.carrier.out.heard.Load()
	c.callerSays(t)
	waitFor(t, "the answer to be playing", func() bool { return c.carrier.out.heard.Load() > before })
	cancel()
	sum := c.ended(t)
	if sum.EndReason != EndCancelled || sum.Faults != 0 {
		t.Errorf("summary %+v, want cancelled with no fault", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
	afterTheCall(t, c)
	if err := c.s.Pipeline().Err(); err != nil {
		t.Errorf("cancellation recorded a fault: %v", err)
	}
}

func TestE2E_TheCallerHangsUpMidAnswer(t *testing.T) {
	t.Parallel()
	c := e2eCall(t, callOpts{ttsFrames: 200, ttsGap: 2 * time.Millisecond})
	before := c.carrier.out.heard.Load()
	c.callerSays(t)
	waitFor(t, "the answer to be playing", func() bool { return c.carrier.out.heard.Load() > before })
	c.carrier.hangUp()
	sum := c.ended(t)
	// The hang-up is the end of the call: not a fault, and no apology said
	// to a dead leg, even if the answer's delivery failed first.
	if sum.EndReason != EndCallEnded || sum.Faults != 0 {
		t.Errorf("summary %+v, want call_ended with no fault", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
	afterTheCall(t, c)
}

// A provider that keeps timing out uses up the fault budget too: two
// apologies, then AP-END, never an endless string of apologies.
func TestE2E_RepeatedTimeoutsEndWithAPEND(t *testing.T) {
	t.Parallel()
	// Streams: 0 ann, 1 OPEN-1, 2 hang, 3 AP-1, 4 hang, 5 AP-1, 6 hang.
	c := e2eCall(t, callOpts{
		ttsFaults: map[int]string{2: "hang", 4: "hang", 6: "hang"}, turnTimeout: 300 * time.Millisecond,
	})
	for i := 0; i < 3; i++ {
		c.callerSays(t)
		waitFor(t, "the answer to be asked for", func() bool { return len(c.gen.asked()) == i+1 })
		if i < 2 {
			waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 4+2*i })
			c.settled(t)
		}
	}
	sum := c.ended(t)
	if sum.EndReason != EndFaultBudget || sum.Timeouts != 3 {
		t.Fatalf("summary %+v, want fault_budget after three timeouts", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1", "AP-1.v1", "AP-END.v1")
	afterTheCall(t, c)
}
