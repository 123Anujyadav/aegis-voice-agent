package voice

import (
	"errors"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// VA-10.2: recognition latency, from the caller's end of speech to the final
// transcript the turn uses, on a fake clock: every duration below is exact.
// Stand-ins only, never a recogniser's performance. Every string is a test
// placeholder.
// ---------------------------------------------------------------------------

// sayFinal delivers a final and waits until the pipeline has taken it: its
// arrival time is stamped as the pipeline reads it, before the observer sees
// it, so once the observer has it the clock may move.
func (r *deadlineRig) sayFinal(t *testing.T, s *controlStream, text string) {
	t.Helper()
	before := r.finalsSeen()
	s.say(text, true)
	waitFor(t, "the final to be taken", func() bool { return r.finalsSeen() > before })
}

func (r *deadlineRig) finalsSeen() int {
	r.obs.mu.Lock()
	defer r.obs.mu.Unlock()
	n := 0
	for i := range r.obs.transcript {
		if r.obs.transcript[i].IsFinal {
			n++
		}
	}
	return n
}

// recognitionLatency is the histogram's count and sum for reason.
func recognitionLatency(r *deadlineRig, reason string) (uint64, float64) {
	h := r.metrics.RecognitionLatency
	return h.Count(reason), h.Sum(reason)
}

func noRecognitionLatency(t *testing.T, r *deadlineRig) {
	t.Helper()
	for _, reason := range []string{ReasonOK, ReasonRecognitionCut} {
		if n, _ := recognitionLatency(r, reason); n != 0 {
			t.Errorf("%d recognition latencies recorded as %s, want none", n, reason)
		}
	}
}

func wantRecognitionLatency(t *testing.T, r *deadlineRig, reason string, count uint64, sum float64) {
	t.Helper()
	if n, s := recognitionLatency(r, reason); n != count || s != sum {
		t.Errorf("%s: %d observations summing %gs, want %d summing %gs", reason, n, s, count, sum)
	}
}

func TestRecognitionLatency_FromTheEndOfSpeechToTheFinal(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]time.Duration{
		"normal":  300 * time.Millisecond,
		"delayed": 1200 * time.Millisecond,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadlineRig(t, nil)
			s := r.open(t)
			r.endSpeaking(t, s)
			r.clock.Advance(wait)
			r.sayFinal(t, s, "test placeholder question")
			r.clock.Advance(time.Second) // the recogniser closing late is not its latency
			s.finish()
			r.report(t, 1)
			wantRecognitionLatency(t, r, ReasonOK, 1, wait.Seconds())
		})
	}
}

// A caller still talking at the deadline: from the cut to the final the grace
// brought. No final in the grace: nothing.
func TestRecognitionLatency_TheDeadlineAndItsGrace(t *testing.T) {
	t.Parallel()

	t.Run("a final in the grace", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		r.reachDeadline(t, s)
		r.clock.Advance(time.Second)
		r.sayFinal(t, s, "test placeholder words")
		s.finish()
		r.report(t, 1)
		wantRecognitionLatency(t, r, ReasonRecognitionCut, 1, 1)
		wantRecognitionLatency(t, r, ReasonOK, 0, 0)
	})

	t.Run("no final in the grace", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		s.say("test placeholder partial", false)
		r.reachDeadline(t, s)
		r.expireGrace(t, s)
		if rep := r.report(t, 1); rep.Outcome != OutcomeTimeout {
			t.Fatalf("the turn was %+v", rep)
		}
		noRecognitionLatency(t, r)
	})
}

// No final transcript, no recognition latency: a recogniser that failed, and a
// call that ended first.
func TestRecognitionLatency_NoFinalIsNoMeasurement(t *testing.T) {
	t.Parallel()

	t.Run("the recogniser fails", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		r.endSpeaking(t, s)
		s.say("test placeholder partial", false)
		s.failure = errors.New("test recogniser failed")
		s.finish()
		if rep := r.report(t, 1); rep.Outcome != OutcomeFailed {
			t.Fatalf("the turn was %+v", rep)
		}
		noRecognitionLatency(t, r)
	})

	t.Run("the call ends first", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		r.endSpeaking(t, s)
		s.say("test placeholder question", true) // final, but the turn never takes it
		r.hangUp(t)
		noRecognitionLatency(t, r)
	})
}

// A late result of an older turn, delivered on this turn's stream, is not this
// turn's final: the latency runs to the turn's own.
func TestRecognitionLatency_ALateResultIsNotTheFinal(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.endSpeaking(t, s)
	r.clock.Advance(100 * time.Millisecond)
	s.sayAs("ses-pipeline-t0", "late placeholder words", true)
	r.clock.Advance(300 * time.Millisecond)
	r.sayFinal(t, s, "test placeholder question")
	s.finish()
	r.report(t, 1)
	wantRecognitionLatency(t, r, ReasonOK, 1, 0.4)
}

// Two finals in one turn: one measurement, to the final the turn uses (the
// last).
func TestRecognitionLatency_OneMeasurementPerTurn(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.endSpeaking(t, s)
	r.clock.Advance(200 * time.Millisecond)
	r.sayFinal(t, s, "test placeholder")
	r.clock.Advance(300 * time.Millisecond)
	r.sayFinal(t, s, "test placeholder question")
	s.finish()
	r.report(t, 1)
	wantRecognitionLatency(t, r, ReasonOK, 1, 0.5)
}

// Consecutive turns: each measured from its own end of speech; a turn with
// none is not measured from the turn before.
func TestRecognitionLatency_ConsecutiveTurnsDoNotContaminate(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	turn := func(n int, endpoint bool, wait time.Duration) {
		t.Helper()
		waitFor(t, "listening", func() bool { return r.fsm.State() == StateListening })
		s := r.open(t)
		if endpoint {
			r.endSpeaking(t, s)
		}
		r.clock.Advance(wait)
		r.sayFinal(t, s, "test placeholder question")
		s.finish()
		r.report(t, n)
	}
	turn(1, true, 300*time.Millisecond)
	turn(2, false, 900*time.Millisecond) // no end of speech: not measured
	turn(3, true, 700*time.Millisecond)
	wantRecognitionLatency(t, r, ReasonOK, 2, 1.0)
}

// A final that arrived before, or exactly at, the end of speech has no
// positive duration: nothing is recorded rather than a negative or a zero.
func TestRecognitionLatency_AFinalBeforeTheEndOfSpeechIsNotMeasured(t *testing.T) {
	t.Parallel()
	for name, gap := range map[string]time.Duration{
		"before":     500 * time.Millisecond,
		"exactly at": 0,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadlineRig(t, nil)
			s := r.open(t)
			r.sayFinal(t, s, "test placeholder question")
			r.clock.Advance(gap)
			r.endSpeaking(t, s)
			s.finish()
			r.report(t, 1)
			noRecognitionLatency(t, r)
		})
	}
}
