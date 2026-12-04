package voice

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	audiointel "github.com/callscreen/callscreen-platform/packages/go/audiointel"
	media "github.com/callscreen/callscreen-platform/packages/go/media"
)

// ---------------------------------------------------------------------------
// VA-10.6: ADR-0041 R2 evidence. Barge-in with the REAL voice-activity
// detector inside the pipeline.
//
// Every other barge-in test in this package scripts the detection (bargeIntel)
// so that it is deterministic. This one puts a real audiointel.Session behind
// the pipeline's Intelligence port and feeds it synthetic caller speech while
// the agent is speaking, so the detection, the agent-speaking gate, the
// debounce and staleness checks and the interruption are all audiointel's own.
//
// What it measures, and what it does not:
//   - onset latency: from where the caller's speech began to the detection, in
//     MEDIA time (audiointel's OnsetLatency). This is upstream of the 20 ms
//     budget, which starts at the detection (docs/audio-intelligence/BARGE_IN.md).
//   - detection to the controller returning, on the real clock (Latency).
//   - frames of the interrupted turn that reached the sink after the
//     interruption was delivered.
//
// It is NOT the ADR-0004 §12 / ADR-0011 C4 end-to-end figure: there is no
// media-relay, no carrier leg, no real synthesiser, no echo (the stand-in
// synthesiser's frames are silent), and the caller is a synthetic signal. The
// set-up frames are written every 2 ms; the interrupting speech is paced at
// the real 20 ms, after the queue has drained, so the frame count is exact.
// It narrows the unmeasured part of the budget to what lies outside this
// process.
// ---------------------------------------------------------------------------

// recordingIntel forwards every frame to a real audiointel.Session unchanged
// and records the barge-in decisions it returns. It makes no judgement.
type recordingIntel struct {
	inner Intelligence

	mu        sync.Mutex
	frames    int
	decisions []recordedBargeIn

	// vadSilent is whether the detector's last verdict was silence: a new
	// onset, and so a barge-in, needs the previous speech run to have ended.
	vadSilent bool

	// onDelivered runs on the ingest goroutine immediately after an
	// interruption was delivered: the instant after which nothing from the
	// interrupted turn may reach the caller.
	onDelivered func()
}

type recordedBargeIn struct {
	frame   int
	outcome audiointel.BargeInOutcome
	latency time.Duration
	onset   time.Duration
}

func (r *recordingIntel) Analyze(
	ctx context.Context, f media.Frame, state audiointel.ConversationState,
	controller audiointel.SpeechController, envelope audiointel.OutboundEnvelope,
) (audiointel.Analysis, error) {
	a, err := r.inner.Analyze(ctx, f, state, controller, envelope)

	r.mu.Lock()
	r.frames++
	r.vadSilent = err == nil && a.VAD.State == audiointel.VADSilence
	var hook func()
	if a.BargeIn.Detected {
		r.decisions = append(r.decisions, recordedBargeIn{
			frame: r.frames, outcome: a.BargeIn.Outcome,
			latency: a.BargeIn.Latency, onset: a.BargeIn.OnsetLatency,
		})
		if a.BargeIn.Outcome == audiointel.BargeInDelivered {
			hook = r.onDelivered
		}
	}
	r.mu.Unlock()

	if hook != nil {
		hook()
	}
	return a, err
}

func (r *recordingIntel) frameCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.frames
}

func (r *recordingIntel) silent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.vadSilent
}

func (r *recordingIntel) deliveredCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, d := range r.decisions {
		if d.outcome == audiointel.BargeInDelivered {
			n++
		}
	}
	return n
}

func (r *recordingIntel) delivered() (recordedBargeIn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.decisions {
		if d.outcome == audiointel.BargeInDelivered {
			return d, true
		}
	}
	return recordedBargeIn{}, false
}

type realVADRun struct {
	attempts             int
	speechToDetectFrames int
	onset                time.Duration
	latency              time.Duration
	leaked               int
	withheld             uint64
}

// runRealVADBargeIn plays one call: background noise, a caller turn, the
// agent's answer, then the caller talking over the agent.
func runRealVADBargeIn(t *testing.T) realVADRun {
	t.Helper()

	// A long answer: the stand-in recogniser answers at once, so the agent starts
	// while the caller is still talking, and must still be talking after the
	// caller's first speech run has ended.
	h := newBargeHarness(t, bargeOpts{framesPerChunk: 120})

	format := media.PCM16Mono16k()
	aiRuntime, err := audiointel.New(audiointel.DefaultConfig(format))
	if err != nil {
		t.Fatalf("audiointel.New: %v", err)
	}
	t.Cleanup(func() { _, _ = aiRuntime.Stop(context.Background()) })

	session, err := aiRuntime.Open(context.Background(), audiointel.SessionContext{
		Call:      audiointel.CallID("call-adr0041-r2"),
		Direction: audiointel.DirectionInbound,
		Language:  audiointel.Language("en-gb"),
		Format:    format,
	})
	if err != nil {
		t.Fatalf("audiointel Open: %v", err)
	}

	intel := &recordingIntel{inner: session}
	cfg := h.pipeline.cfg
	cfg.Intel = intel
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p

	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = h.pipeline.Disconnect() })

	gen := audiointel.NewSignalGenerator(format, 20*time.Millisecond)
	const noiseAmp = 0.002

	// write stamps each frame with the real arrival time just before it is
	// written, so audiointel's staleness check compares real instants, and
	// counts the frames the pipeline accepted.
	accepted := 0
	write := func(next func() media.Frame, pause time.Duration) {
		gen.SetArrival(time.Now())
		f := next()
		err := h.pipeline.WriteFrame(f)
		switch {
		case err == nil:
			accepted++
		case !errors.Is(err, ErrBackpressure) && !errors.Is(err, ErrSessionClosed):
			t.Fatalf("WriteFrame: %v", err)
		}
		time.Sleep(pause)
	}
	noise := func() media.Frame { return gen.Noise(noiseAmp, 1)[0] }
	speech := func() media.Frame { return gen.NormalSpeech(1)[0] }

	fail := func(what string) {
		t.Helper()
		intel.mu.Lock()
		decisions := append([]recordedBargeIn(nil), intel.decisions...)
		intel.mu.Unlock()
		t.Fatalf("%s (%d frames accepted, %d analysed; state %s; barge-in decisions %+v)",
			what, accepted, intel.frameCount(), h.fsm.State(), decisions)
	}
	until := func(d time.Duration, next func() media.Frame, cond func() bool, what string) {
		deadline := time.Now().Add(d)
		for !cond() {
			if time.Now().After(deadline) {
				fail(what + ": not reached within " + d.String())
			}
			write(next, 2*time.Millisecond)
		}
	}
	// drain waits until every accepted frame has been analysed, so the next
	// frame written is the next frame the detector sees.
	drain := func() {
		deadline := time.Now().Add(10 * time.Second)
		for intel.frameCount() < accepted {
			if time.Now().After(deadline) {
				fail("the ingest queue did not drain")
			}
			time.Sleep(time.Millisecond)
		}
	}

	// 1. Background noise, long enough for the noise floor to settle.
	for i := 0; i < 100; i++ {
		write(noise, 2*time.Millisecond)
	}

	// 2. The caller's first turn, then quiet until the agent answers.
	for i := 0; i < 40; i++ {
		write(speech, 2*time.Millisecond)
	}
	for i := 0; i < 30; i++ {
		write(noise, 2*time.Millisecond)
	}

	// 3. The caller talks over the agent. The baseline is taken by the hook,
	// on the ingest goroutine, at the instant the interruption was delivered;
	// the channel publishes it.
	var leakedBaseline int
	baselineTaken := make(chan struct{})
	var baselineOnce sync.Once
	intel.mu.Lock()
	intel.onDelivered = func() {
		baselineOnce.Do(func() {
			leakedBaseline = h.out.countFrom(0)
			close(baselineTaken)
		})
	}
	intel.mu.Unlock()
	isDelivered := func() bool {
		select {
		case <-baselineTaken:
			return true
		default:
			return false
		}
	}

	// A detection can be judged stale or refused if the runner stalls; a new
	// detection then needs a new onset, so quiet is written and it is tried
	// again. Speech is paced at the real 20 ms frame interval, so no backlog
	// builds behind the detector.
	speechFrom, attempts := 0, 0
	for attempts < 3 && !isDelivered() {
		attempts++
		until(20*time.Second, noise, func() bool {
			return intel.silent() && h.out.count() > 0 && h.fsm.State() == StateSpeaking
		}, "the caller silent while the agent speaks")
		drain()
		if n := h.tts.streamCount(); n != 1 {
			fail("expected the agent's first answer to be the only synthesis stream, found " +
				strconv.Itoa(n))
		}

		intel.mu.Lock()
		before := len(intel.decisions)
		intel.mu.Unlock()
		speechFrom = intel.frameCount() + 1
		for i := 0; i < 50 && !isDelivered(); i++ {
			write(speech, 20*time.Millisecond)
			intel.mu.Lock()
			judged := len(intel.decisions) > before
			intel.mu.Unlock()
			if judged && !isDelivered() {
				drain() // the hook may still be running for this frame
				if !isDelivered() {
					break // not delivered (stale or refused): try again
				}
			}
		}
	}
	if !isDelivered() {
		fail("no barge-in was delivered in " + strconv.Itoa(attempts) + " attempts")
	}

	d, ok := intel.delivered()
	if !ok {
		t.Fatal("the interruption hook ran but no delivered decision was recorded")
	}
	if n := intel.deliveredCount(); n != 1 {
		fail("expected exactly one delivered interruption, found " + strconv.Itoa(n))
	}

	// Let anything still in flight land, then count what the interrupted turn
	// managed to play after the interruption.
	time.Sleep(300 * time.Millisecond)
	baseline := leakedBaseline // published by close(baselineTaken)

	return realVADRun{
		attempts:             attempts,
		speechToDetectFrames: d.frame - speechFrom + 1,
		onset:                d.onset,
		latency:              d.latency,
		leaked:               h.out.countFrom(0) - baseline,
		withheld:             h.pipeline.StaleFramesBlocked(),
	}
}

func TestEvidence_BargeInWithRealVoiceActivityDetection(t *testing.T) {
	t.Parallel()

	const runs = 5
	results := make([]realVADRun, 0, runs)
	for i := 0; i < runs; i++ {
		results = append(results, runRealVADBargeIn(t))
	}

	minOnsetFrames := audiointel.DefaultConfig(media.PCM16Mono16k()).VAD.MinOnsetFrames

	var maxFrames, maxLeaked, maxAttempts int
	var maxOnset, maxLatency time.Duration
	for i, r := range results {
		// Structural facts, asserted: the real detector caught the caller
		// within a bounded number of caller frames, delivered the
		// interruption, and the interrupted turn stopped.
		if r.speechToDetectFrames < minOnsetFrames {
			t.Errorf("run %d: detected after %d caller frames, fewer than the "+
				"detector's MinOnsetFrames (%d): the frame accounting is wrong",
				i, r.speechToDetectFrames, minOnsetFrames)
		}
		if r.speechToDetectFrames > 10 {
			t.Errorf("run %d: the real detector needed %d caller frames (%s of "+
				"speech) to interrupt the agent", i, r.speechToDetectFrames,
				time.Duration(r.speechToDetectFrames)*20*time.Millisecond)
		}
		if r.leaked > 1 {
			t.Errorf("run %d: %d frames of the interrupted turn reached the sink "+
				"after the interruption was delivered (at most the one already in "+
				"the sink may finish)", i, r.leaked)
		}
		if r.withheld == 0 {
			t.Errorf("run %d: no frames were withheld; the interruption did not cut "+
				"off queued agent audio", i)
		}
		maxFrames = max(maxFrames, r.speechToDetectFrames)
		maxLeaked = max(maxLeaked, r.leaked)
		maxOnset = max(maxOnset, r.onset)
		maxLatency = max(maxLatency, r.latency)
		maxAttempts = max(maxAttempts, r.attempts)
	}

	t.Logf("ADR-0041 R2 EVIDENCE: barge-in with the REAL audiointel detector in "+
		"the voice pipeline, %d runs\n"+
		"  caller frames from speech start to the detection (max): %d "+
		"(the synthetic speech's first frame is below the onset threshold, then "+
		"MinOnsetFrames = %d confirm; 20 ms frames)\n"+
		"  onset latency, media time (max): %s  [upstream of the 20 ms budget]\n"+
		"  detection -> controller returned, real clock (max): %s\n"+
		"  frames of the interrupted turn played after the interruption (max): %d\n"+
		"  attempts needed (max; more than 1 means a detection was stale or refused): %d\n"+
		"  NOT measured here: media-relay, the carrier leg, a real synthesiser, "+
		"echo, real caller audio.",
		runs, maxFrames, minOnsetFrames, maxOnset, maxLatency, maxLeaked, maxAttempts)
}
