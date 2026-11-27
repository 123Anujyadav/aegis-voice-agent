package voicesession

import (
	"slices"
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
)

// ---------------------------------------------------------------------------
// VA-8 §4: a model that stalls mid-answer, under the dispatcher's DEFAULT
// stall check (MaxChunkGap, 2 s), on a fake clock the test advances exactly.
// The turn timeout (30 s here, 60 s by default) is far away, so the stall
// check is what ends the answer — as it would in production.
// Every string is a test placeholder.
// ---------------------------------------------------------------------------

const (
	stallSentence = "Test placeholder first sentence."
	stallFragment = "And then"
	defaultGap    = 2 * time.Second // rt.DefaultDispatcherConfig().MaxChunkGap
)

func stallTokens() []string { return []string{stallSentence + " " + stallFragment} }

// stallAnswer lets the model say its first sentence, then stalls it for
// exactly the default gap, checking that nothing gives up a moment early.
func stallAnswer(t *testing.T, c *call, clock *rt.FakeClock, generation int) {
	t.Helper()
	before := countOf(c.tts.spoken(), stallSentence)
	waitFor(t, "the first sentence to reach the voice", func() bool {
		return countOf(c.tts.spoken(), stallSentence) > before && c.gen.stream(generation) != nil
	})
	stream := c.gen.stream(generation)

	// The gap timer, re-armed by the sentence's token, is the one waiter.
	clock.BlockUntil(1)
	clock.Advance(defaultGap - time.Millisecond)
	if stream.stopped() {
		t.Fatal("the model was stopped before its stall reached the default gap")
	}
	clock.Advance(time.Millisecond)
	waitFor(t, "the stalled model to be stopped", stream.stopped)
}

func countOf(said []string, text string) int {
	n := 0
	for _, s := range said {
		if s == text {
			n++
		}
	}
	return n
}

// Within the fault budget: a fault, the apology, the half-said answer never
// counted as delivered, and the next turn answered.
func TestStall_AStalledModelIsAFaultAndTheCallRecovers(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{
		genFaults: map[int]string{0: "stall"}, genClock: clock,
		tokens: stallTokens(), turnTimeout: 30 * time.Second,
	})

	c.callerSays(t)
	stallAnswer(t, c, clock, 0)
	c.settled(t)

	// Delivered: the sentence the model completed. Not delivered: the
	// fragment it stalled in, which no flush may speak, and the answer as a
	// whole, which is not kept as context.
	if said := c.tts.spoken(); slices.Contains(said, stallFragment) {
		t.Errorf("the fragment the model stalled in was spoken: %q", said)
	}
	if n := len(c.s.historyMessages()); n != 0 {
		t.Errorf("the stalled answer was kept as context (%d messages)", n)
	}

	// Recovery: the next turn is answered in full.
	asked := len(c.gen.asked())
	c.callerSays(t)
	waitFor(t, "the next answer", func() bool { return len(c.gen.asked()) > asked })
	waitFor(t, "the next answer to be kept", func() bool { return len(c.s.historyMessages()) == 2 })
	c.settled(t)
	c.carrier.hangUp()
	sum := c.ended(t)

	if sum.Faults != 1 || sum.Timeouts != 0 || sum.Answered != 1 || sum.EndReason != EndCallEnded {
		t.Errorf("summary %+v, want one fault (not a timeout), one answer, and the caller's own hang-up", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1")
	afterTheCall(t, c)
}

// Beyond the fault budget: the second stall ends the call with the approved
// fault-end prompt.
func TestStall_RepeatedStallsBeyondTheBudgetEndTheCall(t *testing.T) {
	t.Parallel()
	clock := rt.NewFakeClock(time.Time{})
	c := e2eCall(t, callOpts{
		genFaults: map[int]string{0: "stall", 1: "stall"}, genClock: clock,
		tokens: stallTokens(), turnTimeout: 30 * time.Second, faultBudget: 1,
	})

	c.callerSays(t)
	stallAnswer(t, c, clock, 0)
	c.settled(t)

	c.callerSays(t)
	stallAnswer(t, c, clock, 1)
	sum := c.ended(t)

	if sum.Faults != 2 || sum.Timeouts != 0 || sum.Answered != 0 || sum.EndReason != EndFaultBudget {
		t.Errorf("summary %+v, want two faults ending the call on its fault budget", sum)
	}
	wantSpoken(t, sum.Spoken, testAnnouncementID, "OPEN-1.v1", "AP-1.v1", "AP-END.v1")
	if said := c.tts.spoken(); slices.Contains(said, stallFragment) {
		t.Errorf("a fragment the model stalled in was spoken: %q", said)
	}
	afterTheCall(t, c)
}
