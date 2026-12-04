package voice

import (
	"errors"
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-10.1: session speech's first-frame latency, and the caller-perceived
// response latency (end of speech to first response frame). Stand-ins only:
// these prove the measurement, never a provider's performance. Every string
// is a test placeholder.
// ---------------------------------------------------------------------------

// endSpeaking confirms the caller's end of speech and waits until the pipeline
// has recorded it: the recogniser's end of audio follows the record at once.
func (r *raceRig) endSpeaking(t *testing.T, s *controlStream) {
	t.Helper()
	r.intel.endpoint()
	r.frame(t)
	waitFor(t, "the endpoint to be recorded", func() bool { return s.ended.Load() >= 1 })
}

// speakResponse starts session speech and waits until it has ended and the
// floor is back with the caller.
func (r *raceRig) speakResponse(t *testing.T, response bool) {
	t.Helper()
	waitFor(t, "listening", func() bool { return r.fsm.State() == StateListening })
	before := r.out.count()
	if _, err := r.pipeline.SpeakTurn(SpeakRequest{ID: "test-speech", Text: "Test placeholder.", Response: response}); err != nil {
		t.Fatalf("SpeakTurn: %v", err)
	}
	waitFor(t, "the speech to be heard", func() bool { return r.out.count() > before })
	waitFor(t, "the floor back", func() bool { return r.fsm.State() == StateListening })
}

func answers(r *raceRig) uint64 { return r.metrics.ResponseLatency.Count(ResponseAnswer) }
func prompts(r *raceRig) uint64 { return r.metrics.ResponseLatency.Count(ResponsePrompt) }

// ---- caller-perceived response latency -----------------------------------------

func TestResponseLatency_AnAnswerIsMeasuredFromTheEndOfSpeech(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.endSpeaking(t, s)
	r.clock.Advance(1500 * time.Millisecond) // recognition, planning, generation, synthesis
	s.say("test placeholder question", true)
	s.finish()
	if rep := r.report(t, 1); rep.Outcome != OutcomeCompleted {
		t.Fatalf("the turn was %+v", rep)
	}
	h := r.metrics.ResponseLatency
	if h.Count(ResponseAnswer) != 1 || h.Sum(ResponseAnswer) != 1.5 {
		t.Errorf("answer: %d observations summing %gs, want one of 1.5s", h.Count(ResponseAnswer), h.Sum(ResponseAnswer))
	}
	// A response the turn has already had: a later response prompt finds the
	// end of speech consumed, and nothing is counted twice.
	r.speakResponse(t, true)
	if n := prompts(r.raceRig); n != 0 {
		t.Errorf("a second response was measured from the same end of speech (%d)", n)
	}
}

// A caller still talking at the deadline waits from the cut.
func TestResponseLatency_ACallerCutByTheDeadlineWaitsFromTheCut(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.reachDeadline(t, s)
	r.clock.Advance(500 * time.Millisecond)
	s.say("test placeholder words", true)
	s.finish()
	r.report(t, 1)
	if h := r.metrics.ResponseLatency; h.Count(ResponseAnswer) != 1 || h.Sum(ResponseAnswer) != 0.5 {
		t.Errorf("answer: %d observations summing %gs, want one of 0.5s", h.Count(ResponseAnswer), h.Sum(ResponseAnswer))
	}
}

// A turn whose recogniser finished before any end of speech was confirmed has
// no start: nothing is recorded rather than a guess.
func TestResponseLatency_NoEndOfSpeechIsNoMeasurement(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	s.say("test placeholder question", true)
	s.finish()
	if rep := r.report(t, 1); rep.Outcome != OutcomeCompleted {
		t.Fatalf("the turn was %+v", rep)
	}
	if n := answers(r.raceRig); n != 0 {
		t.Errorf("%d answers measured with no end of speech", n)
	}
}

// A response prompt (an apology after a turn that produced nothing) ends the
// latency; speech the session starts on its own does not.
func TestResponseLatency_AResponsePromptEndsItAndOtherSpeechDoesNot(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.endSpeaking(t, s)
	s.finish() // nothing recognised: no answer
	r.report(t, 1)
	r.clock.Advance(2 * time.Second)

	r.speakResponse(t, false)
	if n := prompts(r.raceRig); n != 0 {
		t.Errorf("speech that is not a response was measured (%d)", n)
	}
	r.speakResponse(t, true)
	if h := r.metrics.ResponseLatency; h.Count(ResponsePrompt) != 1 || h.Sum(ResponsePrompt) != 2 {
		t.Errorf("prompt: %d observations summing %gs, want one of 2s", h.Count(ResponsePrompt), h.Sum(ResponsePrompt))
	}
	r.speakResponse(t, true)
	if n := prompts(r.raceRig); n != 1 {
		t.Errorf("the same end of speech was measured %d times", n)
	}
}

// A new turn clears the last one's end of speech: it can never measure a later
// response.
func TestResponseLatency_AStaleEndOfSpeechNeverMeasuresALaterResponse(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	first := r.open(t)
	r.endSpeaking(t, first)
	first.finish()
	r.report(t, 1)

	waitFor(t, "listening", func() bool { return r.fsm.State() == StateListening })
	second := r.open(t) // no endpoint this time
	second.finish()
	r.report(t, 2)

	r.speakResponse(t, true)
	if n := prompts(r.raceRig); n != 0 {
		t.Errorf("a response was measured from an earlier turn's end of speech (%d)", n)
	}
}

// No response audio, no measurement: a voice that cannot open, and a call
// that ends while the voice is silent.
func TestResponseLatency_NoResponseAudioIsNoMeasurement(t *testing.T) {
	t.Parallel()

	t.Run("the voice fails", func(t *testing.T) {
		t.Parallel()
		clock := rt.NewFakeClock(time.Time{})
		tts := &recordingTTS{id: "tts-test", framesPerChunk: 1, openErr: errors.New("test voice missing")}
		r := newRaceRig(t, harnessOpts{}, newControlSTT(), tts, func(c *PipelineConfig) { c.Clock = clock })
		r.speak(t)
		s := waitOn(t, "the recogniser opening", r.stt.streams)
		r.endSpeaking(t, s)
		s.say("test placeholder question", true)
		s.finish()
		if rep := r.report(t, 1); rep.Outcome != OutcomeFailed {
			t.Fatalf("the turn was %+v", rep)
		}
		if n := answers(r); n != 0 {
			t.Errorf("%d answers measured with no audio", n)
		}
	})

	t.Run("the call ends first", func(t *testing.T) {
		t.Parallel()
		clock := rt.NewFakeClock(time.Time{})
		tts := &recordingTTS{id: "tts-test", framesPerChunk: 1, audioFault: "hang"}
		r := newRaceRig(t, harnessOpts{}, newControlSTT(), tts, func(c *PipelineConfig) { c.Clock = clock })
		r.speak(t)
		s := waitOn(t, "the recogniser opening", r.stt.streams)
		r.endSpeaking(t, s)
		s.say("test placeholder question", true)
		s.finish()
		waitFor(t, "the answer to be underway", func() bool { return r.fsm.State().AgentHoldsFloor() })
		r.hangUp(t)
		if n := answers(r); n != 0 {
			t.Errorf("%d answers measured for a call that ended before any audio", n)
		}
	})
}

// ---- session speech's first frame ---------------------------------------------

func TestSpeechFirstAudio_IsRecordedOncePerSpeechThatSpoke(t *testing.T) {
	t.Parallel()
	h := newHarness(t, harnessOpts{})
	obs := withSpeakObserver(t, h)
	startSpeaking(t, h)
	for range 2 {
		waitFor(t, "listening", func() bool { return h.fsm.State() == StateListening })
		if err := h.pipeline.Speak(speakReq(true)); err != nil {
			t.Fatalf("Speak: %v", err)
		}
		if rep := obs.next(t, 10*time.Second); rep.Outcome != OutcomeCompleted {
			t.Fatalf("the speech was %+v", rep)
		}
	}
	if n := h.metrics.SpeechFirstAudio.Count("tts-test", string(OutcomeCompleted)); n != 2 {
		t.Errorf("%d first frames recorded for two speeches", n)
	}
}

// A speech that delivered no frame records nothing, however it ended.
func TestSpeechFirstAudio_NoFrameIsNoMeasurement(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]harnessOpts{
		"the voice cannot open":   {ttsOpenErr: errors.New("test voice missing")},
		"the voice produces none": {ttsFault: "crash"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, o)
			obs := withSpeakObserver(t, h)
			startSpeaking(t, h)
			if err := h.pipeline.Speak(speakReq(true)); err != nil {
				t.Fatalf("Speak: %v", err)
			}
			if rep := obs.next(t, 10*time.Second); rep.Outcome == OutcomeCompleted {
				t.Fatalf("the speech was %+v", rep)
			}
			assertNoSpeechLatency(t, h)
		})
	}

	t.Run("the call ends first", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, harnessOpts{ttsFault: "hang"})
		obs := withSpeakObserver(t, h)
		startSpeaking(t, h)
		if err := h.pipeline.Speak(speakReq(true)); err != nil {
			t.Fatalf("Speak: %v", err)
		}
		waitFor(t, "the speech to hold the floor", func() bool { return h.fsm.State().AgentHoldsFloor() })
		_ = h.pipeline.Disconnect()
		if rep := obs.next(t, 10*time.Second); rep.Outcome != OutcomeCancelled {
			t.Fatalf("the speech was %+v", rep)
		}
		assertNoSpeechLatency(t, h)
	})
}

func assertNoSpeechLatency(t *testing.T, h *harness) {
	t.Helper()
	for _, o := range AllTurnOutcomes() {
		if n := h.metrics.SpeechFirstAudio.Count("tts-test", string(o)); n != 0 {
			t.Errorf("a speech with no frame recorded a first frame (%s: %d)", o, n)
		}
	}
}

var _ speech.TTSProvider = (*recordingTTS)(nil)

// A late endpoint for a turn that is no longer the latest (it raced the next
// turn's opening) is dropped: it could only be stale (VA-10.1 review L1).
func TestResponseLatency_ALateMarkForAnOlderTurnIsDropped(t *testing.T) {
	t.Parallel()
	r := newDeadlineRig(t, nil)
	s := r.open(t)
	r.pipeline.markEndOfSpeech("ses-pipeline-t0") // not the turn opened last
	s.finish()
	r.report(t, 1)
	r.speakResponse(t, true)
	if n := prompts(r.raceRig); n != 0 {
		t.Errorf("a mark for an older turn was measured (%d)", n)
	}
}
