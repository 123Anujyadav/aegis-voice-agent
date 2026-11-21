package voice

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/audiointel"
	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/media"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// VA-1: the call-flow scenario harness
// ---------------------------------------------------------------------------
//
// A scripted call through the real voice pipeline and the REAL conversation
// engine. Everything around them is a deterministic test double, in test code
// only:
//
//   - audio intelligence: turnsIntel (speech onsets and endpoints by frame) or,
//     for barge-in, the existing bargeIntel with the real audiobridge adapter;
//   - recognition and synthesis: the existing recordingSTT and recordingTTS;
//   - generation and governance: the existing scriptedGenerator and
//     scriptedGovernor;
//   - the conversation engine: real, with the deterministic fixedClassifier,
//     behind the test-only callDriver, which supplies the lifecycle events no
//     production component sends yet (G2).
//
// No model, no recogniser, no network, no telephony. What a scenario proves is
// the orchestration and the engine's decisions, not speech quality.

// turnsIntel is scripted audio intelligence over several turns: a speech
// onset and an endpoint on given frame numbers (1-based, counted per call).
type turnsIntel struct {
	mu     sync.Mutex
	frames int
	onsets map[int]bool
	ends   map[int]bool
}

// newTurnsIntel takes one {onset, endpoint} pair per caller turn. No pairs is a
// caller who never speaks.
func newTurnsIntel(turns ...[2]int) *turnsIntel {
	s := &turnsIntel{onsets: map[int]bool{}, ends: map[int]bool{}}
	for _, tr := range turns {
		s.onsets[tr[0]] = true
		s.ends[tr[1]] = true
	}
	return s
}

func (s *turnsIntel) Analyze(
	_ context.Context, _ media.Frame, _ audiointel.ConversationState,
	_ audiointel.SpeechController, _ audiointel.OutboundEnvelope,
) (audiointel.Analysis, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames++
	var a audiointel.Analysis
	a.VAD.OnsetConfirmed = s.onsets[s.frames]
	a.Endpoint.Confirmed = s.ends[s.frames]
	return a, nil
}

func (s *turnsIntel) analyzed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames
}

// turnObserver records every turn's outcome and report, in arrival order.
type turnObserver struct {
	mu       sync.Mutex
	outcomes []TurnOutcome
	reasons  []string
	reports  []TurnReport
	chunks   int
	done     chan TurnReport
}

func newTurnObserver() *turnObserver { return &turnObserver{done: make(chan TurnReport, 32)} }

// Compile-time proof that the call flows receive turn reports.
var _ TurnReportObserver = (*turnObserver)(nil)

func (o *turnObserver) OnTranscript(speech.TranscriptSegment) {}

func (o *turnObserver) OnResponseChunk(speech.Chunk) {
	o.mu.Lock()
	o.chunks++
	o.mu.Unlock()
}

func (o *turnObserver) OnTurnComplete(outcome TurnOutcome, reason string) {
	o.mu.Lock()
	o.outcomes = append(o.outcomes, outcome)
	o.reasons = append(o.reasons, reason)
	o.mu.Unlock()
}

// OnTurnReport arrives after OnTurnComplete, on the same goroutine, so a turn
// is signalled ended only once both have been recorded. A turn the call's end
// cut short is recorded and not signalled: nothing waits on it.
func (o *turnObserver) OnTurnReport(r TurnReport) {
	o.mu.Lock()
	o.reports = append(o.reports, r)
	o.mu.Unlock()
	if r.Outcome == OutcomeCancelled {
		return
	}
	select { // never block a pipeline goroutine; count() still sees every outcome
	case o.done <- r:
	default:
	}
}

// next waits for the next turn to end and returns its outcome.
func (o *turnObserver) next(t *testing.T, d time.Duration) TurnOutcome {
	t.Helper()
	return o.nextReport(t, d).Outcome
}

// nextReport waits for the next turn to end and returns its report.
func (o *turnObserver) nextReport(t *testing.T, d time.Duration) TurnReport {
	t.Helper()
	select {
	case r := <-o.done:
		return r
	case <-time.After(d):
		o.mu.Lock()
		defer o.mu.Unlock()
		t.Fatalf("no turn ended within %s (outcomes so far %v)", d, o.outcomes)
		return TurnReport{}
	}
}

// allReports returns every report so far.
func (o *turnObserver) allReports() []TurnReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]TurnReport(nil), o.reports...)
}

func (o *turnObserver) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.outcomes)
}

// callFlow is one scripted call.
type callFlow struct {
	*harness
	driver *callDriver
	turns  *turnObserver
	seq    uint64
}

// clearSegments is a recognised question with a reported confidence.
func clearSegments() []speech.TranscriptSegment {
	return finalSegments("I would like to check my balance", 0.9)
}

// newCallFlow builds the pipeline from harness options, then swaps in the
// call driver as the planner, a turn observer and, when given, the audio
// intelligence script. Nothing else in the harness changes.
func newCallFlow(t *testing.T, o harnessOpts, intel Intelligence) *callFlow {
	t.Helper()
	if o.segments == nil {
		o.segments = clearSegments()
	}
	base := newHarness(t, o)
	return wireCallFlow(t, base, intel)
}

func wireCallFlow(t *testing.T, base *harness, intel Intelligence) *callFlow {
	t.Helper()
	c := &callFlow{harness: base, driver: newCallDriver(t), turns: newTurnObserver()}
	cfg := base.pipeline.cfg
	cfg.Planner = c.driver
	cfg.Observer = c.turns
	if intel != nil {
		cfg.Intel = intel
	}
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	c.pipeline = p
	c.planner = nil
	// The harness's own observer and scripted intelligence are not wired to
	// this pipeline; leave nothing that looks usable.
	c.obs = nil
	c.intel = nil
	return c
}

// answer is the call being connected and greeted (driver R1, R2). The
// pipeline has no path to speak the greeting (G5); the engine is told it was.
func (c *callFlow) answer(t *testing.T) {
	t.Helper()
	wantStep(t, "call answered", c.driver.CallAnswered(), conversation.ActionRespond, conversation.StateGreeting)
	wantStep(t, "greeting spoken", c.driver.GreetingSpoken(), conversation.ActionWait, conversation.StateListening)
}

func (c *callFlow) start(t *testing.T) {
	t.Helper()
	if err := c.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.pipeline.Disconnect() })
}

// feed writes n frames. A frame the pipeline refuses because the session has
// closed, or under backpressure, is the pipeline working, not a test error.
func (c *callFlow) feed(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		err := c.pipeline.WriteFrame(testFrame(c.seq))
		c.seq++
		if err != nil && !errors.Is(err, ErrSessionClosed) && !errors.Is(err, ErrBackpressure) {
			t.Fatalf("WriteFrame(%d): %v", c.seq-1, err)
		}
	}
}

// utterances returns the engine's decisions on the pipeline's utterances.
func (c *callFlow) utterances() []driverStep {
	var out []driverStep
	steps := c.driver.steps()
	for i := range steps {
		s := &steps[i]
		if s.Source == "pipeline" {
			out = append(out, *s)
		}
	}
	return out
}

// assertDeclaredHistory fails on any FSM transition the table does not declare.
func assertDeclaredHistory(t *testing.T, fsm *SessionFSM) {
	t.Helper()
	for _, c := range fsm.History() {
		if !CanTransition(c.From, c.To) {
			t.Errorf("undeclared transition %s -> %s", c.From, c.To)
		}
	}
}

func historyHas(fsm *SessionFSM, to SessionState) bool {
	for _, c := range fsm.History() {
		if c.To == to {
			return true
		}
	}
	return false
}

// A greeted call, then two caller turns, each answered: the engine responds to
// both, each answer is synthesised on its own stream, and after each the
// session and the engine are back to listening.
func TestCallFlow_GreetingThenTwoTurnExchange(t *testing.T) {
	t.Parallel()
	c := newCallFlow(t, harnessOpts{}, newTurnsIntel([2]int{1, 3}, [2]int{11, 13}))
	c.answer(t)
	c.start(t)

	for turn := 1; turn <= 2; turn++ {
		feed := 3
		if turn == 2 {
			feed = 10
		}
		c.feed(t, feed)
		r := c.turns.nextReport(t, 15*time.Second)
		if r.Outcome != OutcomeCompleted || !r.Planned || r.FramesSpoken == 0 {
			t.Fatalf("turn %d was reported %+v, want completed, planned and spoken", turn, r)
		}
		step, sent := c.driver.AfterReport(r)
		if !sent {
			t.Fatalf("turn %d: no lifecycle event for a completed turn", turn)
		}
		wantStep(t, "answer spoken", step, conversation.ActionWait, conversation.StateListening)
		if got := c.tts.streamCount(); got != turn {
			t.Errorf("after turn %d, %d synthesis streams; want %d", turn, got, turn)
		}
	}

	us := c.utterances()
	if len(us) != 2 {
		t.Fatalf("the engine received %d utterances, want 2", len(us))
	}
	for i := range us {
		s := &us[i]
		if s.Plan.Action != conversation.ActionRespond {
			t.Errorf("utterance %d: the engine planned %v (%q), want respond", i+1, s.Plan.Action, s.Plan.Reason)
		}
	}
	if c.out.count() == 0 {
		t.Error("no synthesised audio reached the caller")
	}
	if c.fsm.Terminal() || c.fsm.State() != StateListening {
		t.Errorf("after two turns the session is in %s, want listening", c.fsm.State())
	}
	assertDeclaredHistory(t, c.fsm)
}

// The caller talks over the answer: the pipeline interrupts its own speech,
// the engine is told (R4) and gives the floor back, and what the caller said
// while barging in is heard and answered.
//
// WHERE R4 COMES FROM. The orchestrator learns of the barge-in from the
// session's state-change event (speaking -> interrupted), which the FSM
// publishes synchronously, in transition order, on the ingest goroutine,
// before the session returns to listening and before the next frame can open
// the caller's next turn. It must NOT wait for the observer's turn outcome:
// the interrupted turn reports OnTurnComplete from its own goroutine, after the
// session has moved on, so the caller's next turn can be reported first (G9).
// A driver that waited for the outcome told the engine too late: the engine,
// still "speaking", dropped the caller's barge-in speech as a backchannel. That
// was this test's earlier flake (reasons [ok barge_in] under -race).
func TestCallFlow_BargeInHandsTheFloorBackToTheCaller(t *testing.T) {
	t.Parallel()
	// A long answer, so the barge-in lands while it is still being spoken.
	long := make([]string, 24)
	for i := range long {
		long[i] = " This is one sentence of a long answer?"
	}
	var driver atomic.Pointer[callDriver]
	var told atomic.Int32
	b := newBargeHarness(t, bargeOpts{
		bargeAt: 0, tokens: long, tokenGap: 40 * time.Millisecond,
		onStateEvent: func(_ context.Context, e VoiceEvent) {
			if e.Type == EventStateChanged && e.To == StateInterrupted {
				if d := driver.Load(); d != nil {
					d.CallerBargedIn() // R4, in transition order
					told.Add(1)
				}
			}
		},
	})
	b.stt.segments = clearSegments() // read when the recogniser opens, after Start
	c := wireCallFlow(t, b.harness, b.intel)
	driver.Store(c.driver)
	c.answer(t)
	c.start(t)

	// The answer is being spoken to the caller.
	deadline := time.Now().Add(20 * time.Second)
	for c.out.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the answer never reached the caller")
		}
		c.feed(t, 1)
		time.Sleep(2 * time.Millisecond)
	}

	// The caller barges in on the next frame, and keeps the frames coming
	// until both turns have ended: the interrupted answer, and the caller's
	// barge-in turn.
	b.intel.mu.Lock()
	b.intel.bargeAt = b.intel.frames + 1
	b.intel.mu.Unlock()
	deadline = time.Now().Add(40 * time.Second) // the barge-in turn speaks a long answer
	for c.turns.count() < 2 {
		if time.Now().After(deadline) {
			c.turns.mu.Lock()
			reasons := append([]string(nil), c.turns.reasons...)
			c.turns.mu.Unlock()
			t.Fatalf("two turns did not end (reasons %v; history %v; utterances %+v)",
				reasons, c.fsm.History(), c.utterances())
		}
		c.feed(t, 1)
		time.Sleep(2 * time.Millisecond)
	}

	// Outcomes are compared as a set: their order across turns is not
	// guaranteed (G9).
	c.turns.mu.Lock()
	outcomes := append([]TurnOutcome(nil), c.turns.outcomes...)
	c.turns.mu.Unlock()
	seen := map[TurnOutcome]bool{}
	for _, o := range outcomes {
		seen[o] = true
	}
	if !seen[OutcomeInterrupted] || !seen[OutcomeCompleted] {
		t.Fatalf("turn outcomes %v, want one interrupted and one completed", outcomes)
	}
	if told.Load() != 1 {
		t.Fatalf("the engine was told of %d barge-ins, want 1", told.Load())
	}

	// The reports say what each turn did (G10): the interrupted answer had
	// been planned and partly spoken; the barge-in turn was answered.
	for len(c.turns.allReports()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("two turn reports did not arrive: %+v", c.turns.allReports())
		}
		time.Sleep(time.Millisecond)
	}
	for _, r := range c.turns.allReports() {
		switch r.Outcome {
		case OutcomeInterrupted:
			if !r.Planned || r.FramesSpoken == 0 || r.Stage != StageAudioOut {
				t.Errorf("the interrupted answer was reported %+v, want planned and partly spoken", r)
			}
		case OutcomeCompleted:
			if !r.Planned || r.FramesSpoken == 0 {
				t.Errorf("the barge-in turn was reported %+v, want planned and spoken", r)
			}
		}
	}

	// The engine's own order: the first question, the barge-in, then the
	// caller's barge-in speech, which it answered.
	var kinds []conversation.EventKind
	var plans []conversation.Action
	steps := c.driver.steps()
	for i := range steps {
		if steps[i].Kind == conversation.EventStart || steps[i].Kind == conversation.EventGreetingComplete {
			continue
		}
		kinds = append(kinds, steps[i].Kind)
		plans = append(plans, steps[i].Plan.Action)
	}
	wantKinds := []conversation.EventKind{conversation.EventUtterance, conversation.EventInterrupt, conversation.EventUtterance}
	if len(kinds) < 3 || kinds[0] != wantKinds[0] || kinds[1] != wantKinds[1] || kinds[2] != wantKinds[2] {
		t.Fatalf("the engine received %v, want %v first", kinds, wantKinds)
	}
	if plans[1] != conversation.ActionIgnore || plans[2] != conversation.ActionRespond {
		t.Errorf("barge-in planned %v and the caller's barge-in speech %v; want ignore, then respond", plans[1], plans[2])
	}
	if !historyHas(c.fsm, StateInterrupted) {
		t.Error("the session never passed through interrupted")
	}
	if err := c.pipeline.Err(); err != nil {
		t.Errorf("a barge-in recorded a fault: %v", err)
	}
	if c.fsm.Terminal() {
		t.Errorf("a barge-in ended the call (state %s)", c.fsm.State())
	}
	assertDeclaredHistory(t, c.fsm)
}
