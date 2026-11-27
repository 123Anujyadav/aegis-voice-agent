package voicesession

import (
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// VA-9: the recognition deadline through the whole call (owner decisions
// D1-D4), on one fake clock shared by the pipeline and the session: the
// deadline, its grace and the silence timer all advance only when the test
// says. Every string is a test placeholder.
// ---------------------------------------------------------------------------

const (
	approvedUtterance = 30 * time.Second // D1: the session's default
	approvedGrace     = 2 * time.Second  // D4: the pipeline's default
)

// callerStarts plays the start of an utterance whose end the endpoint never
// confirms: a caller who keeps talking, or noise.
func (c *call) callerStarts(t *testing.T) {
	t.Helper()
	c.listening(t)
	c.intel.script(actOnset)
	if got := c.carrier.send(1); got != 1 {
		t.Fatalf("the carrier accepted %d of 1 caller frame", got)
	}
}

// transcribing waits for the i-th recogniser to be open. The turn is seen
// transcribing only once its deadline is running.
func (c *call) transcribing(t *testing.T, i int) *sttStream {
	t.Helper()
	waitFor(t, "the turn to be transcribing", func() bool {
		return c.s.fsm.State() == voice.StateTranscribing && c.stt.stream(i) != nil
	})
	return c.stt.stream(i)
}

// reachDeadline advances to the deadline — nothing a millisecond before — and
// waits for the caller's audio to be ended, after which the grace is running.
func reachDeadline(t *testing.T, clock *rt.FakeClock, s *sttStream, limit time.Duration) {
	t.Helper()
	clock.Advance(limit - time.Millisecond)
	if s.ended.Load() != 0 {
		t.Fatal("the caller's audio was ended before the deadline")
	}
	clock.Advance(time.Millisecond)
	waitFor(t, "the deadline to end the caller's audio", func() bool { return s.ended.Load() == 1 })
}

func expireGrace(clock *rt.FakeClock) { clock.Advance(approvedGrace) }

// D3: a recogniser that produced nothing by the end of its grace has failed.
// The caller hears AP-1, the failure is charged, and the next turn is
// answered.
func TestDeadlineCall_NothingRecognisedIsAP1AndCharged(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{clock: clock, stt: []heard{{hang: true}, {text: "test placeholder question", conf: 0.9}}})

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, approvedUtterance)
	expireGrace(clock)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
	c.settled(t)

	asked := len(c.gen.asked())
	c.callerSays(t)
	waitFor(t, "the next answer", func() bool { return len(c.gen.asked()) > asked })
	waitFor(t, "the next answer to be kept", func() bool { return len(c.s.historyMessages()) == 2 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)

	if sum.RecognitionTimeouts != 1 || sum.RecognitionNoResults != 1 || sum.Answered != 1 || sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want one recognition timeout with no result, then an answered turn", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1")
	afterTheCall(t, c)
}

// D3: repeated recognisers producing nothing end the call on the existing
// fault budget.
func TestDeadlineCall_RepeatedNothingEndsTheCallOnTheBudget(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{clock: clock, faultBudget: 1, stt: []heard{{hang: true}, {hang: true}}})

	for i := range 2 {
		c.callerStarts(t)
		s := c.transcribing(t, i)
		reachDeadline(t, clock, s, approvedUtterance)
		expireGrace(clock)
		if i == 0 {
			waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
			c.settled(t)
		}
	}
	sum := c.ended(t)
	if sum.RecognitionNoResults != 2 || sum.EndReason != EndFaultBudget {
		t.Errorf("summary %+v, want two failures ending the call on its fault budget", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1", "AP-END.v1")
	afterTheCall(t, c)
}

// D3: a recogniser that was hearing the caller but did not finish is not
// charged — even with no fault budget at all, the call goes on after AP-1.
func TestDeadlineCall_ARecogniserHearingTheCallerIsNotCharged(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{
		clock: clock, faultBudget: -1,
		stt: []heard{{partial: "test placeholder", hang: true}, {text: "test placeholder question", conf: 0.9}},
	})

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, approvedUtterance)
	expireGrace(clock)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
	c.settled(t)
	c.callerSays(t)
	waitFor(t, "the next answer to be kept", func() bool { return len(c.s.historyMessages()) == 2 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)

	if sum.RecognitionTimeouts != 1 || sum.RecognitionNoResults != 0 || sum.Answered != 1 || sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want an uncharged recognition timeout and the call going on", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1")
	afterTheCall(t, c)
}

// D2: a caller still talking at the deadline is answered on what was heard,
// passed on as complete, exactly — and the cut is counted.
func TestDeadlineCall_ACutTurnIsAnsweredOnWhatWasHeard(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	const said = "test placeholder words of a caller cut off by the deadline"
	c := e2eCall(t, callOpts{clock: clock, stt: []heard{{text: said, conf: 0.9, onEnd: true}}})

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, approvedUtterance)
	waitFor(t, "the answer to be kept", func() bool { return len(c.s.historyMessages()) == 2 })
	c.settled(t)

	msgs := c.gen.asked()[0].Messages
	if got := msgs[len(msgs)-1].Content; got != said {
		t.Errorf("the model got %q, want exactly what was heard", got)
	}
	c.carrier.hangUp()
	sum := c.ended(t)
	if sum.RecognitionCuts != 1 || sum.RecognitionTimeouts != 0 || sum.Answered != 1 {
		t.Errorf("summary %+v, want one cut turn, answered", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
	afterTheCall(t, c)
}

// D3: a hang-up during recognition, or during the grace, is not charged and
// says nothing.
func TestDeadlineCall_AHangUpIsNeverCharged(t *testing.T) {
	t.Parallel()
	for name, inGrace := range map[string]bool{"during recognition": false, "during the grace": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := rt.NewFakeClock(time.Time{})
			c := e2eCall(t, callOpts{clock: clock, faultBudget: -1, stt: []heard{{hang: true}}})
			c.callerStarts(t)
			s := c.transcribing(t, 0)
			if inGrace {
				reachDeadline(t, clock, s, approvedUtterance)
			}
			c.carrier.hangUp()
			sum := c.ended(t)
			if sum.RecognitionTimeouts != 0 || sum.RecognitionNoResults != 0 || sum.EndReason != EndCallEnded {
				t.Errorf("summary %+v, want only the caller's hang-up", sum)
			}
			wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1")
			afterTheCall(t, c)
		})
	}
}

// The silence timer and the recognition deadline are separate and never run
// at once: 29 s of a caller holding the floor brings no silence prompt
// (window 6 s), the deadline ends the turn at 30 s, and only once the floor is
// the caller's again does silence count — SIL-1 6 s after AP-1.
func TestDeadlineCall_SilenceAndRecognitionAreSeparateTimers(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{
		clock: clock, silence: SilencePolicy{Window: 6 * time.Second, Reprompts: 2},
		stt: []heard{{hang: true}},
	})
	clock.BlockUntil(1) // the silence timer, armed after OPEN-1

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	clock.Advance(approvedUtterance - time.Second) // over four silence windows
	if s.ended.Load() != 0 {
		t.Fatal("recognition was ended early")
	}
	clock.Advance(time.Second)
	waitFor(t, "the deadline to end the caller's audio", func() bool { return s.ended.Load() == 1 })
	expireGrace(clock)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
	c.settled(t)

	// The floor is the caller's again: silence counts from here.
	clock.BlockUntil(1)
	clock.Advance(6 * time.Second)
	waitFor(t, "the silence prompt", func() bool { return c.tts.openedCount() >= 4 })
	c.carrier.hangUp()
	sum := c.ended(t)
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1", "SIL-1.v1")
	afterTheCall(t, c)
}

// The deadline is configurable: 10 s when configured so.
func TestDeadlineCall_TheDeadlineIsConfigurable(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{clock: clock, utterance: 10 * time.Second, stt: []heard{{hang: true}}})
	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, 10*time.Second)
	expireGrace(clock)
	waitFor(t, "the apology", func() bool { return c.tts.openedCount() >= 3 })
	c.carrier.hangUp()
	if sum := c.ended(t); sum.RecognitionNoResults != 1 {
		t.Errorf("summary %+v, want the configured deadline to have ended the turn", sum)
	}
	afterTheCall(t, c)
}
