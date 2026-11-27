package voice

import (
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// VA-10c: the staging-readiness measurements are recorded, with bounded
// labels and never a word. Durations on the fake clock are exact. Every string
// is a test placeholder.
// ---------------------------------------------------------------------------

func TestObservability_RecognitionDurationIsMeasuredByHowItEnded(t *testing.T) {
	t.Parallel()

	t.Run("cut by the deadline", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		r.reachDeadline(t, s)
		s.say("test placeholder words", true)
		s.finish()
		r.report(t, 1)
		h := r.metrics.RecognitionSeconds
		if h.Count(ReasonRecognitionCut) != 1 || h.Sum(ReasonRecognitionCut) != testUtterance.Seconds() {
			t.Errorf("recognition_cut: %d observations summing %gs, want one of %gs",
				h.Count(ReasonRecognitionCut), h.Sum(ReasonRecognitionCut), testUtterance.Seconds())
		}
	})

	t.Run("timed out at the end of the grace", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		s.say("test placeholder partial", false)
		r.reachDeadline(t, s)
		r.expireGrace(t, s)
		r.report(t, 1)
		h := r.metrics.RecognitionSeconds
		want := (testUtterance + testGrace).Seconds()
		if h.Count(ReasonRecognitionTimeout) != 1 || h.Sum(ReasonRecognitionTimeout) != want {
			t.Errorf("recognition_timeout: %d observations summing %gs, want one of %gs",
				h.Count(ReasonRecognitionTimeout), h.Sum(ReasonRecognitionTimeout), want)
		}
		if n := r.metrics.RecognitionGraceExpiries.Total(); n != 1 {
			t.Errorf("%d grace expiries counted, want 1", n)
		}
	})

	t.Run("a final in time", func(t *testing.T) {
		t.Parallel()
		r := newDeadlineRig(t, nil)
		s := r.open(t)
		r.clock.Advance(3 * time.Second)
		s.say("test placeholder question", true)
		s.finish()
		r.report(t, 1)
		h := r.metrics.RecognitionSeconds
		if h.Count(ReasonOK) != 1 || h.Sum(ReasonOK) != 3 {
			t.Errorf("ok: %d observations summing %gs, want one of 3s", h.Count(ReasonOK), h.Sum(ReasonOK))
		}
		if n := r.metrics.RecognitionGraceExpiries.Total(); n != 0 {
			t.Errorf("a turn in time counted %d grace expiries", n)
		}
	})
}

func TestObservability_ACutTranscriptIsCounted(t *testing.T) {
	t.Parallel()
	r := newSafetyRig(t, harnessOpts{segments: finalSaying(strings.Repeat("placeholder ", 40))},
		func(c *PipelineConfig) { c.MaxTranscriptChars = 50 })
	r.turn(t)
	if n := r.metrics.TranscriptsCut.Total(); n != 1 {
		t.Errorf("%d cut transcripts counted, want 1", n)
	}
}

// An answered turn records the model's first-token latency by tier and the
// voice's first-frame latency by provider: measurements of the stand-ins here,
// never a claim about a real provider.
func TestObservability_AnAnswerRecordsItsLatencies(t *testing.T) {
	t.Parallel()
	r := newSafetyRig(t, harnessOpts{tokenGap: 5 * time.Millisecond}, nil)
	if outcome, _ := r.turn(t); outcome != OutcomeCompleted {
		t.Fatalf("the turn was %s", outcome)
	}
	tier := r.pipeline.cfg.Tier.String()
	if n := r.metrics.ModelFirstToken.Count(tier); n != 1 {
		t.Errorf("%d first-token observations for tier %q, want 1", n, tier)
	}
	if n := r.metrics.TTSFirstAudio.Count("tts-test"); n != 1 {
		t.Errorf("%d first-frame observations for the voice, want 1", n)
	}
}

func TestObservability_ABargeInRecordsItsStopLatency(t *testing.T) {
	t.Parallel()
	h := newBargeHarness(t, bargeOpts{})
	if err := h.pipeline.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.pipeline.Disconnect() }()
	h.feedUntil(t, 20*time.Second, func() bool { return h.fsm.State().AgentHoldsFloor() })
	h.intel.mu.Lock()
	h.intel.bargeAt = h.intel.frames + 1
	h.intel.mu.Unlock()
	h.feedUntil(t, 20*time.Second, func() bool { return h.pipeline.BargeIns() > 0 })
	if n := h.metrics.BargeInCancel.Count(); n < 1 {
		t.Errorf("%d barge-in stop latencies recorded, want at least 1", n)
	}
}
