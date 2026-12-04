package voice

import (
	"errors"
	"strings"
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
)

// ---------------------------------------------------------------------------
// VA-9: the recognition deadline, against the acceptance criteria of
// docs/voice/RECOGNITION-DEADLINE-DESIGN.md §6. Every timer is on a fake clock
// the test advances exactly; every ordering is fixed by channels. Every string
// is a test placeholder.
// ---------------------------------------------------------------------------

const (
	testUtterance = 30 * time.Second // the owner-approved value (D1)
	testGrace     = 2 * time.Second  // the owner-approved value (D4)
)

// deadlineRig is a raceRig whose pipeline runs on a fake clock with the
// recognition deadline set.
type deadlineRig struct {
	*raceRig
	clock   *rt.FakeClock
	planner *capturingPlanner
}

func newDeadlineRig(t *testing.T, edit func(*PipelineConfig)) *deadlineRig {
	t.Helper()
	clock := rt.NewFakeClock(time.Time{})
	var planner *capturingPlanner
	r := newRaceRig(t, harnessOpts{}, newControlSTT(), nil, func(c *PipelineConfig) {
		c.Clock = clock
		c.MaxUtteranceDuration = testUtterance
		planner = &capturingPlanner{inner: c.Planner}
		c.Planner = planner
		if edit != nil {
			edit(c)
		}
	})
	return &deadlineRig{raceRig: r, clock: clock, planner: planner}
}

// open starts a caller turn and returns its recogniser once its deadline is
// armed (the deadline is the clock's only timer).
func (r *deadlineRig) open(t *testing.T) *controlStream {
	t.Helper()
	r.speak(t)
	s := waitOn(t, "the recogniser opening", r.stt.streams)
	r.clock.BlockUntil(1)
	return s
}

// reachDeadline advances the clock to the deadline, checking nothing happens
// a moment before it, and waits until the caller's audio has been ended.
func (r *deadlineRig) reachDeadline(t *testing.T, s *controlStream) {
	t.Helper()
	r.clock.Advance(testUtterance - time.Millisecond)
	stillPending(t, r.clock, "the deadline")
	r.clock.Advance(time.Millisecond)
	waitFor(t, "the deadline to end the caller's audio", func() bool { return s.ended.Load() == 1 })
	r.clock.BlockUntil(1) // the grace
}

// expireGrace advances the clock through the grace, checking the recogniser
// is not abandoned a moment early.
func (r *deadlineRig) expireGrace(t *testing.T, s *controlStream) {
	t.Helper()
	r.clock.Advance(testGrace - time.Millisecond)
	stillPending(t, r.clock, "the grace")
	if s.closed.Load() {
		t.Fatal("the recogniser was closed before its grace ended")
	}
	r.clock.Advance(time.Millisecond)
}

// stillPending fails unless the clock still holds a timer: Advance fires every
// due timer before it returns, so one that fired early is gone. (The deadline
// and the grace are the pipeline clock's only timers, one at a time.)
func stillPending(t *testing.T, clock *rt.FakeClock, what string) {
	t.Helper()
	pending := make(chan struct{})
	go func() {
		clock.BlockUntil(1)
		close(pending)
	}()
	select {
	case <-pending:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s fired a millisecond early", what)
	}
}

func (r *deadlineRig) heard() []string {
	r.planner.mu.Lock()
	defer r.planner.mu.Unlock()
	var out []string
	for _, e := range r.planner.events {
		out = append(out, e.Utterance.Text)
	}
	return out
}

// Criteria 2 and 8: at exactly the deadline the caller's audio ends, and
// frames after it reach no recogniser and never fail the call.
func TestDeadline_EndsTheCallersAudioAtTheDeadline(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.frame(t)
	waitFor(t, "a frame before the deadline to reach the recogniser", func() bool { return s.writes.Load() >= 1 })

	r.reachDeadline(t, s)
	before := s.writes.Load()
	for range 5 {
		r.frame(t)
	}
	r.intel.onset() // an onset mid-turn opens nothing
	r.frame(t)
	r.drained(t) // every frame handled while the cut turn is still open
	s.say("test placeholder words", true)
	s.finish()
	r.report(t, 1)
	if got := s.writes.Load(); got != before {
		t.Errorf("%d frames reached the recogniser after the deadline", got-before)
	}
	if err := r.pipeline.Err(); err != nil {
		t.Errorf("frames after the deadline failed the call: %v", err)
	}
	if n := len(r.stt.streams); n != 0 {
		t.Errorf("%d recognisers were opened during the cut turn", n)
	}
}

// Criterion 3 and D2: a final within the grace runs the turn, passed to the
// engine as complete — exactly the recogniser's words, nothing added — and
// the cut is recorded on the report and the metric, never in the words.
func TestDeadline_AFinalWithinTheGraceRunsTheTurnAsComplete(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder", false)
	r.reachDeadline(t, s)
	s.say("test placeholder words cut off by the deadline", true)
	s.finish()

	rep := r.report(t, 1)
	if rep.Outcome != OutcomeCompleted || !rep.RecognitionCut {
		t.Errorf("report %+v, want a completed turn recorded as cut by the deadline", rep)
	}
	r.planner.mu.Lock()
	u := r.planner.events[0].Utterance
	r.planner.mu.Unlock()
	if u.Text != "test placeholder words cut off by the deadline" || u.Truncated {
		t.Errorf("the engine got %q (truncated %v), want the recogniser's words exactly, as complete", u.Text, u.Truncated)
	}
	if n := r.metrics.RecognitionDeadlines.Value(ReasonRecognitionCut); n != 1 {
		t.Errorf("recognition_cut counted %d times, want 1", n)
	}
	if !s.closed.Load() {
		t.Error("the cut recogniser was left open")
	}
}

// D2: the cut transcript is still held to MaxTranscriptChars.
func TestDeadline_ACutTranscriptStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, func(c *PipelineConfig) { c.MaxTranscriptChars = 20 })
	s := r.open(t)
	r.reachDeadline(t, s)
	s.say(strings.Repeat("placeholder ", 10), true)
	s.finish()
	rep := r.report(t, 1)
	if !rep.RecognitionCut || !rep.TranscriptCut {
		t.Errorf("report %+v, want both cuts recorded", rep)
	}
	if got := r.heard(); len(got) != 1 || len([]rune(got[0])) > 20 {
		t.Errorf("the engine heard %q, want one utterance of at most 20 characters", got)
	}
}

// Criteria 4 and 5: no final within the grace closes the stream, ends the turn
// as a timeout at recognition, returns the floor, and rejects everything the
// stream delivers afterwards. The next turn is answered.
func TestDeadline_NoFinalInTheGraceIsATimeoutAndTheNextTurnIsAnswered(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder partial", false)
	r.reachDeadline(t, s)
	s.say("test placeholder partial in the grace", false) // finalising: accepted
	r.expireGrace(t, s)

	rep := r.report(t, 1)
	if rep.Outcome != OutcomeTimeout || rep.Stage != StageRecognise || rep.Reason != ReasonRecognitionTimeout {
		t.Errorf("report %+v, want timeout at recognise (recognition_timeout)", rep)
	}
	if !s.closed.Load() {
		t.Error("the abandoned recogniser was not closed")
	}
	if n := r.metrics.ProviderFailures.Total(); n != 0 {
		t.Errorf("a recogniser that was hearing the caller was charged %d failures", n)
	}
	waitFor(t, "listening", func() bool { return r.fsm.State() == StateListening })

	// Late results of the expired turn reach nobody.
	s.say("late placeholder final", true)
	s.finish()

	// The next turn opens its own recogniser and is answered.
	next := r.open(t)
	next.say("test placeholder next question", true)
	next.finish()
	if rep := r.report(t, 2); rep.Outcome != OutcomeCompleted || rep.RecognitionCut {
		t.Errorf("the next turn was reported %+v, want completed and not cut", rep)
	}
	if got := r.heard(); len(got) != 1 || got[0] != "test placeholder next question" {
		t.Errorf("the engine heard %q, want only the next turn's words", got)
	}
	r.obs.mu.Lock()
	defer r.obs.mu.Unlock()
	sawGrace := false
	for _, seg := range r.obs.transcript {
		if strings.Contains(seg.Text, "late placeholder") {
			t.Error("a late result of the expired turn was forwarded")
		}
		if strings.Contains(seg.Text, "in the grace") {
			sawGrace = true
		}
	}
	if !sawGrace {
		t.Error("a partial delivered within the grace was not forwarded")
	}
}

// Criterion 6 and D3: a recogniser that produced nothing at all by the end of
// its grace has failed; its health pays, so the router can move on.
func TestDeadline_ARecogniserThatProducedNothingHasFailed(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.reachDeadline(t, s)
	r.expireGrace(t, s)

	rep := r.report(t, 1)
	if rep.Outcome != OutcomeTimeout || rep.Reason != ReasonRecognitionNoResult {
		t.Errorf("report %+v, want timeout (recognition_no_result)", rep)
	}
	if n := r.metrics.ProviderFailures.Value("stt-test", string(KindSTT), ReasonRecognitionNoResult); n != 1 {
		t.Errorf("the silent recogniser was charged %d failures, want 1", n)
	}
	if n := r.metrics.RecognitionDeadlines.Value(ReasonRecognitionNoResult); n != 1 {
		t.Errorf("recognition_no_result counted %d times, want 1", n)
	}
}

// The recogniser finishing after the deadline without a final is a timeout
// too, not the caller's silence.
func TestDeadline_ARecogniserEndingWithoutAFinalAfterTheDeadlineIsATimeout(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder partial", false)
	r.reachDeadline(t, s)
	s.finish()
	if rep := r.report(t, 1); rep.Outcome != OutcomeTimeout || rep.Reason != ReasonRecognitionTimeout {
		t.Errorf("report %+v, want timeout (recognition_timeout)", rep)
	}
}

// Criterion 7: a hang-up before the deadline or within the grace reports only
// the cancellation — no timeout, no failure, no deadline metric.
func TestDeadline_AHangUpIsOnlyAHangUp(t *testing.T) {
	t.Parallel()
	for name, inGrace := range map[string]bool{"before the deadline": false, "within the grace": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadlineRig(t, nil)
			s := r.open(t)
			if inGrace {
				r.reachDeadline(t, s)
			}
			r.hangUp(t)
			r.assertQuietEnd(t)
			if n := r.metrics.RecognitionDeadlines.Total(); n != 0 {
				t.Errorf("a hang-up was counted as %d deadline outcomes", n)
			}
			if !s.closed.Load() {
				t.Error("the hang-up left the recogniser open")
			}
		})
	}
}

// D4: a recogniser that ignores cancellation — never closes its results — does
// not hold the pipeline: its turn ends at the grace, the call goes on, and the
// pipeline's goroutines all finish at hang-up.
func TestDeadline_ARecogniserIgnoringCancellationIsReleased(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.reachDeadline(t, s)
	r.expireGrace(t, s)
	r.report(t, 1)
	// s never closes its results. The pipeline has stopped reading it.
	next := r.open(t)
	next.say("test placeholder next question", true)
	next.finish()
	r.report(t, 2)
	r.hangUp(t) // waits for every pipeline goroutine
}

// A turn that ends before the deadline is untouched by it, and its timer is
// released.
func TestDeadline_ATurnEndingInTimeIsNotCut(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder question", true)
	s.finish()
	if rep := r.report(t, 1); rep.RecognitionCut || rep.Outcome != OutcomeCompleted {
		t.Errorf("report %+v, want completed and not cut", rep)
	}
	if s.ended.Load() != 0 {
		t.Error("the deadline ended the audio of a turn that finished in time")
	}
	r.clock.Advance(testUtterance + testGrace)
	if n := r.metrics.RecognitionDeadlines.Total(); n != 0 {
		t.Errorf("a finished turn's deadline fired later (%d)", n)
	}
}

func TestDeadline_TheConfigurationIsValidated(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	for _, c := range []struct {
		name  string
		limit time.Duration
		grace time.Duration
		ok    bool
	}{
		{"off", 0, 0, true},
		{"the approved values", 30 * time.Second, 2 * time.Second, true},
		{"the shortest", 5 * time.Second, 0, true},
		{"the longest", 120 * time.Second, 10 * time.Second, true},
		{"too short", 4 * time.Second, 0, false},
		{"too long", 121 * time.Second, 0, false},
		{"negative", -time.Second, 0, false},
		{"grace too long", 30 * time.Second, 11 * time.Second, false},
		{"negative grace", 30 * time.Second, -time.Second, false},
	} {
		cfg := h.pipeline.cfg
		cfg.MaxUtteranceDuration, cfg.RecognitionFinalGrace = c.limit, c.grace
		if _, err := NewPipeline(cfg); (err == nil) != c.ok {
			t.Errorf("%s: NewPipeline error %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

// D2 (VA-9 review M1): a final the recogniser has already sent is what the
// caller said, even if it is slow to close its results — before the deadline
// or within the grace. When the grace ends the turn goes on with it.
func TestDeadline_AFinalSentBeforeASlowCloseIsStillAnswered(t *testing.T) {
	t.Parallel()
	for name, inGrace := range map[string]bool{"final before the deadline": false, "final within the grace": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadlineRig(t, nil)
			s := r.open(t)
			if !inGrace {
				s.say("test placeholder words heard in time", true)
			}
			r.reachDeadline(t, s)
			if inGrace {
				s.say("test placeholder words heard in time", true)
			}
			r.expireGrace(t, s) // the recogniser never closes its results

			rep := r.report(t, 1)
			if rep.Outcome != OutcomeCompleted || !rep.RecognitionCut {
				t.Errorf("report %+v, want a completed turn recorded as cut", rep)
			}
			if got := r.heard(); len(got) != 1 || got[0] != "test placeholder words heard in time" {
				t.Errorf("the engine heard %q, want the final the recogniser sent", got)
			}
			if !s.closed.Load() {
				t.Error("the recogniser was not closed at the end of its grace")
			}
		})
	}
}

// D3 (VA-9 review L1): a recogniser that reports its own failure after the
// deadline is a recognition timeout — the caller hears AP-1 — not a failed
// turn that would leave them in silence.
func TestDeadline_AFailureAfterTheDeadlineIsATimeout(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder partial", false)
	r.reachDeadline(t, s)
	s.failure = errors.New("test recogniser failed")
	s.finish()
	if rep := r.report(t, 1); rep.Outcome != OutcomeTimeout || rep.Reason != ReasonRecognitionTimeout {
		t.Errorf("report %+v, want timeout (recognition_timeout)", rep)
	}
}

// D3 (VA-9 review L2): a recogniser that produced only blanks produced
// nothing, and has failed.
func TestDeadline_BlankSegmentsAreNotWords(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("   ", false)
	r.reachDeadline(t, s)
	r.expireGrace(t, s)
	if rep := r.report(t, 1); rep.Reason != ReasonRecognitionNoResult {
		t.Errorf("report %+v, want recognition_no_result", rep)
	}
}
