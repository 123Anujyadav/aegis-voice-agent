package voicesession

import (
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// VA-10.1, end to end: the session's apology answers the caller, so its first
// frame ends the caller-perceived latency; its own opening does not. Stand-ins
// on a fake clock: a measurement of the mechanism, not of any provider.
func TestResponseLatency_TheApologyAnswersTheCaller(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{clock: clock, stt: []heard{{hang: true}}})
	m := c.s.cfg.Pipeline.Metrics
	if n := m.ResponseLatency.Count(voice.ResponsePrompt); n != 0 {
		t.Fatalf("the opening was measured as a response (%d)", n)
	}

	c.callerStarts(t)
	s := c.transcribing(t, 0)
	reachDeadline(t, clock, s, approvedUtterance) // the caller's speech ends at the cut
	expireGrace(clock)                            // 2 s later, AP-1
	waitFor(t, "the apology to be measured", func() bool { return m.ResponseLatency.Count(voice.ResponsePrompt) == 1 })
	if got := m.ResponseLatency.Sum(voice.ResponsePrompt); got != approvedGrace.Seconds() {
		t.Errorf("the apology came %gs after the caller's speech ended, want %gs", got, approvedGrace.Seconds())
	}
	// The apology's own first frame is recorded when it ends: waited for.
	waitFor(t, "the opening's and the apology's first frames", func() bool {
		return m.SpeechFirstAudio.Count("tts-test", string(voice.OutcomeCompleted)) >= 2
	})
	c.carrier.hangUp()
	c.ended(t)
	afterTheCall(t, c)
}
