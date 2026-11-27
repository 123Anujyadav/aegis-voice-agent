package voice

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	audiointel "github.com/callscreen/callscreen-platform/packages/go/audiointel"
	conversation "github.com/callscreen/callscreen-platform/packages/go/conversation"
	media "github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-8 §2: races, made deterministic.
//
// Each test fixes the order of the racing events with channels — a provider
// that signals when it is entered and waits to be released — rather than with
// sleeps, so the interleaving under test happens on every run. Every string is
// a test placeholder.
// ---------------------------------------------------------------------------

const raceWait = 10 * time.Second

// waitOn returns what ch delivers (or its close), failing the test if nothing
// arrives in time.
func waitOn[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(raceWait):
		t.Fatalf("%s did not happen within %s", what, raceWait)
	}
	var zero T
	return zero
}

// ---- a recogniser the test drives -------------------------------------------

// controlSTT hands every stream it opens to the test, which decides what the
// stream says and when it ends. When openHook is set it runs inside OpenSTT
// before it returns: a test uses it to hold the open while something else
// happens.
type controlSTT struct {
	openHook func(ctx context.Context) error
	streams  chan *controlStream
}

func newControlSTT() *controlSTT { return &controlSTT{streams: make(chan *controlStream, 8)} }

func (c *controlSTT) ID() speech.ProviderID { return "stt-test" }
func (c *controlSTT) Capabilities() speech.Capabilities {
	return speech.Capabilities{
		Streaming: true, PartialResults: true,
		Languages:   []speech.Language{langEN},
		SampleRates: []media.SampleRate{media.Rate16kHz},
	}
}

func (c *controlSTT) OpenSTT(ctx context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	if c.openHook != nil {
		if err := c.openHook(ctx); err != nil {
			return nil, err
		}
	}
	s := &controlStream{cfg: cfg, results: make(chan speech.TranscriptSegment, 16)}
	c.streams <- s
	return s, nil
}

type controlStream struct {
	cfg      speech.STTConfig
	results  chan speech.TranscriptSegment
	closed   atomic.Bool
	finished sync.Once
	seq      atomic.Uint64

	// writes counts the frames the stream accepted; ended counts CloseSend.
	writes, ended atomic.Int64

	// failure, set before finish, is what Err reports after a normal end.
	failure error
}

func (s *controlStream) Err() error { return s.failure }

// say delivers a segment stamped with this stream's own session and turn.
func (s *controlStream) say(text string, final bool) {
	s.sayAs(s.cfg.Turn, text, final)
}

// sayAs delivers a segment stamped with another turn: a late result a provider
// delivers on the wrong stream.
func (s *controlStream) sayAs(turn speech.TurnID, text string, final bool) {
	s.results <- speech.TranscriptSegment{
		Session: s.cfg.Session, Turn: turn, Segment: speech.SegmentID(fmt.Sprintf("seg-%d", s.seq.Load())),
		Sequence: s.seq.Add(1) - 1, Text: text, IsFinal: final, Confidence: 0.9,
	}
}

// finish ends the recogniser's results: the turn then runs on its final.
func (s *controlStream) finish() { s.finished.Do(func() { close(s.results) }) }

func (s *controlStream) Write(media.Frame) error {
	if s.closed.Load() {
		return speech.ErrSpeechSessionClosed
	}
	s.writes.Add(1)
	return nil
}
func (s *controlStream) Results() <-chan speech.TranscriptSegment { return s.results }
func (s *controlStream) CloseSend() error                         { s.ended.Add(1); return nil }
func (s *controlStream) Close() error                             { s.closed.Store(true); return nil }

// onsetIntel confirms a speech onset on the next frame after onset() is called,
// so a test opens each caller turn exactly when it chooses.
type onsetIntel struct {
	next atomic.Bool
	end  atomic.Bool   // the endpoint, on the next frame
	seen atomic.Uint64 // frames analysed
}

func (o *onsetIntel) onset() { o.next.Store(true) }

// endpoint confirms the caller's end of speech on the next frame.
func (o *onsetIntel) endpoint() { o.end.Store(true) }

func (o *onsetIntel) Analyze(
	context.Context, media.Frame, audiointel.ConversationState,
	audiointel.SpeechController, audiointel.OutboundEnvelope,
) (audiointel.Analysis, error) {
	var a audiointel.Analysis
	a.VAD.OnsetConfirmed = o.next.CompareAndSwap(true, false)
	a.Endpoint.Confirmed = o.end.CompareAndSwap(true, false)
	o.seen.Add(1)
	return a, nil
}

// raceRig is a pipeline over a controlSTT, rebuilt with the test's edits.
type raceRig struct {
	*harness
	stt     *controlSTT
	intel   *onsetIntel
	reports *reportObserver
	frames  uint64
}

func newRaceRig(t *testing.T, o harnessOpts, stt *controlSTT, tts speech.TTSProvider, edit func(*PipelineConfig)) *raceRig {
	t.Helper()
	h, obs := newHarnessWith(t, o, stt, tts, nil)
	r := &raceRig{harness: h, stt: stt, intel: &onsetIntel{}, reports: obs}
	cfg := h.pipeline.cfg
	cfg.Intel = r.intel
	if edit != nil {
		edit(&cfg)
	}
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = p.Disconnect() })
	return r
}

// speak opens a caller turn: an onset on the next frame.
func (r *raceRig) speak(t *testing.T) {
	t.Helper()
	r.intel.onset()
	r.frame(t)
}

func (r *raceRig) frame(t *testing.T) {
	t.Helper()
	r.frames++
	if err := r.pipeline.WriteFrame(testFrame(r.frames)); err != nil {
		t.Fatalf("WriteFrame: %v", err)
	}
}

// drained waits until every frame written so far has been analysed.
func (r *raceRig) drained(t *testing.T) {
	t.Helper()
	waitFor(t, "every frame to be analysed", func() bool { return r.intel.seen.Load() == r.frames })
}

// report waits for the n-th turn report (1-based).
func (r *raceRig) report(t *testing.T, n int) TurnReport {
	t.Helper()
	deadline := time.After(raceWait)
	for len(r.reports.all()) < n {
		select {
		case <-r.reports.arrived:
		case <-deadline:
			t.Fatalf("turn report %d did not arrive; have %+v", n, r.reports.all())
		}
	}
	return r.reports.all()[n-1]
}

// hangUp ends the call and waits until every pipeline goroutine has finished.
func (r *raceRig) hangUp(t *testing.T) {
	t.Helper()
	if err := r.pipeline.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	waitOn(t, "the pipeline's end", r.pipeline.Done())
}

// assertQuietEnd checks a call that ended during a turn reported nothing but
// the cancellation: no completed turn, no provider failure, no fault.
func (r *raceRig) assertQuietEnd(t *testing.T) {
	t.Helper()
	if err := r.pipeline.Err(); err != nil {
		t.Errorf("a hang-up was recorded as the pipeline's fault: %v", err)
	}
	if n := r.metrics.ProviderFailures.Total(); n != 0 {
		t.Errorf("%d provider failures were counted for a hang-up", n)
	}
	if n := r.metrics.TurnsCompleted.Total(); n != 0 {
		t.Errorf("%d turns were counted completed for a call that ended mid-turn", n)
	}
	for _, e := range r.obs.order() {
		if e == "turn_complete" {
			t.Error("the observer was told a turn completed after the hang-up")
		}
	}
	for _, rep := range r.reports.all() {
		if rep.Outcome != OutcomeCancelled {
			t.Errorf("a turn the hang-up ended was reported %s (%s)", rep.Outcome, rep.Reason)
		}
	}
}

// ---- 1. a barge-in during the model's retry wait -------------------------------

// failOnceGenerator fails the first generation as unavailable and says so on
// failed; later generations delegate. It records the turn each generation was
// for: the barge-in that ends the wait also opens the caller's next turn,
// whose own generation is not a retry.
type failOnceGenerator struct {
	inner  Generator
	calls  atomic.Int64
	failed chan struct{}

	mu    sync.Mutex
	turns []TurnID
}

func (g *failOnceGenerator) forTurn(turn TurnID) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, t := range g.turns {
		if t == turn {
			n++
		}
	}
	return n
}

func (g *failOnceGenerator) Generate(ctx context.Context, spec rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error) {
	if s, ok := sinks[0].(*synthesisSink); ok {
		g.mu.Lock()
		g.turns = append(g.turns, s.turn)
		g.mu.Unlock()
	}
	if g.calls.Add(1) == 1 {
		close(g.failed)
		return nil, fmt.Errorf("%w: test model busy", rt.ErrProviderUnavailable)
	}
	return g.inner.Generate(ctx, spec, sinks...)
}

// The retry waits an hour: only the barge-in can end the wait, and the model
// must not be asked again for a turn the caller has taken back.
func TestRace_ABargeInDuringTheRetryWaitEndsTheTurnWithoutARetry(t *testing.T) {
	t.Parallel()
	h := newBargeHarness(t, bargeOpts{})
	gen := &failOnceGenerator{inner: h.gen, failed: make(chan struct{})}
	cfg := h.pipeline.cfg
	cfg.Generator, cfg.GenerateRetries, cfg.GenerateRetryBackoff = gen, 1, time.Hour
	reports := newReportObserver()
	cfg.Observer = reports
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline, h.obs = p, reports.recordingObserver
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = p.Disconnect() }()

	// The first generation has failed: the turn is now in its retry wait,
	// holding the floor.
	h.feedUntil(t, raceWait, func() bool {
		select {
		case <-gen.failed:
			return true
		default:
			return false
		}
	})
	if !h.fsm.State().AgentHoldsFloor() {
		t.Fatalf("the session is %s during the retry wait, want the agent holding the floor", h.fsm.State())
	}

	h.intel.mu.Lock()
	h.intel.bargeAt = h.intel.frames + 1
	h.intel.mu.Unlock()
	h.feedUntil(t, raceWait, func() bool { return p.BargeIns() > 0 })

	rep := reports.first(t, raceWait)
	if rep.Outcome != OutcomeInterrupted {
		t.Errorf("the turn was reported %s (%s), want interrupted", rep.Outcome, rep.Reason)
	}
	if n := gen.forTurn(rep.Turn); n != 1 {
		t.Errorf("the model was asked %d times for the interrupted turn, want once: no retry after the caller took the floor back", n)
	}
	if err := p.Err(); err != nil {
		t.Errorf("a barge-in was recorded as a fault: %v", err)
	}
}

// ---- 2. a hang-up while recognition is opening ------------------------------------

func TestRace_AHangUpWhileRecognitionOpens(t *testing.T) {
	t.Parallel()
	for name, returnStream := range map[string]bool{
		// The recogniser honours its context and gives up (STT-P1).
		"the open is abandoned": false,
		// The recogniser finishes opening just as the call ends.
		"the open completes after the hang-up": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entered := make(chan struct{})
			stt := newControlSTT()
			stt.openHook = func(ctx context.Context) error {
				close(entered)
				<-ctx.Done() // held until the hang-up
				if returnStream {
					return nil
				}
				return ctx.Err()
			}
			r := newRaceRig(t, harnessOpts{}, stt, nil, nil)
			r.speak(t)
			waitOn(t, "the recogniser opening", entered)
			r.hangUp(t)

			if returnStream {
				s := waitOn(t, "the late stream", stt.streams)
				if !s.closed.Load() {
					t.Error("a recogniser that opened after the hang-up was left open")
				}
			}
			r.assertQuietEnd(t)
			if n := r.planner.calls.Load(); n != 0 {
				t.Errorf("the engine was asked %d times", n)
			}
		})
	}
}

// ---- 3. recognition completing as the call is cancelled ------------------------------

// gatedPlanner holds the engine's answer until released, saying when it has
// been asked.
type gatedPlanner struct {
	inner   Planner
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedPlanner) Handle(e conversation.Event) (conversation.Plan, error) {
	close(g.entered)
	<-g.release
	return g.inner.Handle(e)
}

// open releases the engine, once; registered as a cleanup too, so a test that
// fails early leaves no goroutine waiting on the gate.
func (g *gatedPlanner) open() { g.once.Do(func() { close(g.release) }) }

func TestRace_RecognitionCompletingAsTheCallIsCancelled(t *testing.T) {
	t.Parallel()

	// The cancellation wins: the final arrives after the call ended. It reaches
	// nobody — the turn goroutine has gone, and the stream is closed.
	t.Run("cancellation first", func(t *testing.T) {
		t.Parallel()
		r := newRaceRig(t, harnessOpts{}, newControlSTT(), nil, nil)
		r.speak(t)
		s := waitOn(t, "the recogniser opening", r.stt.streams)
		s.say("test placeholder", false)
		r.hangUp(t)
		s.say("test placeholder question", true)
		s.finish()

		r.assertQuietEnd(t)
		if !s.closed.Load() {
			t.Error("the hang-up left the recogniser open")
		}
		if n := r.planner.calls.Load(); n != 0 {
			t.Errorf("a final delivered after the hang-up reached the engine (%d plans)", n)
		}
	})

	// Recognition wins: the engine is already planning when the call ends. The
	// turn ends cancelled — nothing is generated or spoken to a dead line.
	t.Run("completion first", func(t *testing.T) {
		t.Parallel()
		var gate *gatedPlanner
		gen := &countingGenerator{}
		r := newRaceRig(t, harnessOpts{}, newControlSTT(), nil, func(c *PipelineConfig) {
			gate = &gatedPlanner{inner: c.Planner, entered: make(chan struct{}), release: make(chan struct{})}
			t.Cleanup(gate.open)
			gen.inner = c.Generator
			c.Planner, c.Generator = gate, gen
		})
		r.speak(t)
		s := waitOn(t, "the recogniser opening", r.stt.streams)
		s.say("test placeholder question", true)
		s.finish()
		waitOn(t, "the engine being asked", gate.entered)
		if err := r.pipeline.Disconnect(); err != nil {
			t.Fatalf("Disconnect: %v", err)
		}
		gate.open()
		waitOn(t, "the pipeline's end", r.pipeline.Done())

		r.assertQuietEnd(t)
		if n := gen.calls.Load(); n != 0 {
			t.Errorf("the model was asked %d times after the hang-up", n)
		}
		if n := len(r.tts.submissions()); n != 0 {
			t.Errorf("%d clauses were sent to the voice after the hang-up", n)
		}
		if len(r.reports.all()) != 1 {
			t.Errorf("reports %+v, want exactly one (cancelled)", r.reports.all())
		}
	})
}

// ---- 4. a late transcript after a timeout ------------------------------------------

// A turn times out while answering. Its recogniser is already closed, so it
// can say nothing more on its own stream — but a provider that reuses one
// connection can deliver the timed-out turn's late result on the NEXT turn's
// stream. The segment is stamped with the old turn, and the pipeline must not
// take it for the new caller's words.
func TestRace_ALateTranscriptAfterATimeoutIsNotTheNextTurnsWords(t *testing.T) {
	t.Parallel()
	tts := &firstFailsTTS{
		first: &recordingTTS{id: "tts-test", framesPerChunk: 1, audioFault: "hang"},
		rest:  &recordingTTS{id: "tts-test", framesPerChunk: 1},
	}
	var planner *capturingPlanner
	r := newRaceRig(t, harnessOpts{turnTimeout: 300 * time.Millisecond}, newControlSTT(), tts, func(c *PipelineConfig) {
		planner = &capturingPlanner{inner: c.Planner}
		c.Planner = planner
	})

	r.speak(t)
	first := waitOn(t, "the first recogniser", r.stt.streams)
	first.say("first placeholder question", true)
	first.finish()
	if rep := r.report(t, 1); rep.Outcome != OutcomeTimeout {
		t.Fatalf("the first turn was reported %s (%s), want timeout", rep.Outcome, rep.Reason)
	}

	waitFor(t, "listening", func() bool { return r.fsm.State() == StateListening })
	r.speak(t)
	second := waitOn(t, "the second recogniser", r.stt.streams)
	second.say("second placeholder question", true)
	second.sayAs(first.cfg.Turn, "late placeholder words for the first turn", true)
	second.finish()
	if rep := r.report(t, 2); rep.Outcome != OutcomeCompleted {
		t.Fatalf("the second turn was reported %s (%s), want completed", rep.Outcome, rep.Reason)
	}

	planner.mu.Lock()
	defer planner.mu.Unlock()
	if len(planner.events) != 2 {
		t.Fatalf("the engine heard %d utterances, want 2", len(planner.events))
	}
	if got := planner.events[1].Utterance.Text; got != "second placeholder question" {
		t.Errorf("the second turn was heard as %q: a late result for the first turn was taken for it", got)
	}
	r.obs.mu.Lock()
	defer r.obs.mu.Unlock()
	for _, seg := range r.obs.transcript {
		if strings.Contains(seg.Text, "late placeholder") {
			t.Error("the late result was forwarded to the observer")
		}
	}
}

// waitFor polls cond until it holds; for state that has no signal of its own.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(raceWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, raceWait)
		}
		time.Sleep(time.Millisecond)
	}
}
