package voice

import (
	"sync"
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
)

// ---------------------------------------------------------------------------
// The call driver: a TEST-ONLY stand-in for the session orchestrator (G2)
// ---------------------------------------------------------------------------
//
// The pipeline sends the conversation engine one kind of event: the caller's
// utterance (pipeline.go, runTurn). The real engine needs the whole call
// lifecycle, and refuses or stalls without it:
//
//   - before EventStart it ignores the caller ("overlap_denied");
//   - during the greeting it queues the caller ("floor_queued") until
//     EventGreetingComplete;
//   - after every answer it stays in "speaking" until EventSpeechComplete;
//   - silence, barge-in, timeouts, faults and the hang-up reach its policy only
//     as EventSilence, EventInterrupt, EventTimeout, EventFault and EventHangup.
//
// No production component sends those today; the pipeline's documentation
// assigns transfer, escalation and hang-up to "the layer above", and that layer
// (a session orchestrator) does not exist. This driver plays it, in tests only,
// so scenarios can run the REAL engine through a whole call, and so the
// responsibilities a future orchestrator must take on are written down as code
// (see docs/voice/SESSION-ORCHESTRATOR-RESPONSIBILITIES.md).
//
// It also SERIALISES access: conversation.Conversation.Handle takes no lock,
// and the pipeline calls the planner on its own goroutine while lifecycle
// events arrive from others. A real orchestrator must do the same.
//
// It is not production orchestration and must never move out of _test.go
// files under the current authorisation.
type callDriver struct {
	mu   sync.Mutex
	conv *conversation.Conversation
	log  []driverStep
}

// driverStep is one event the engine received, and what it decided.
type driverStep struct {
	Source string // "pipeline" (an utterance from runTurn) or "driver"
	Kind   conversation.EventKind
	Plan   conversation.Plan
	Err    error
	State  conversation.State
}

// newCallDriver wraps a fresh REAL engine with the deterministic classifier.
// The call has not started.
func newCallDriver(t *testing.T) *callDriver {
	t.Helper()
	eng, err := conversation.NewEngine(conversation.DefaultConfig(), conversation.WithClassifier(fixedClassifier{}))
	if err != nil {
		t.Fatalf("conversation.NewEngine: %v", err)
	}
	conv, err := eng.Begin(conversation.ConversationID("conv-driver"), "")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	return &callDriver{conv: conv}
}

// Handle is the voice.Planner the pipeline is given: every utterance goes
// through the same lock as the lifecycle events.
func (d *callDriver) Handle(e conversation.Event) (conversation.Plan, error) {
	return d.deliver("pipeline", e)
}

func (d *callDriver) deliver(source string, e conversation.Event) (conversation.Plan, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	plan, err := d.conv.Handle(e)
	d.log = append(d.log, driverStep{Source: source, Kind: e.Kind, Plan: plan, Err: err, State: d.conv.State()})
	return plan, err
}

func (d *callDriver) send(kind conversation.EventKind, reason string) driverStep {
	_, _ = d.deliver("driver", conversation.Event{Kind: kind, Party: conversation.PartyCaller, Reason: reason})
	return d.last()
}

// The lifecycle, one method per responsibility.

// CallAnswered: the call is connected and the agent may greet (EventStart).
func (d *callDriver) CallAnswered() driverStep { return d.send(conversation.EventStart, "answered") }

// GreetingSpoken: the greeting has finished playing (EventGreetingComplete).
func (d *callDriver) GreetingSpoken() driverStep {
	return d.send(conversation.EventGreetingComplete, "greeted")
}

// AnswerSpoken: the agent's answer has finished playing (EventSpeechComplete).
func (d *callDriver) AnswerSpoken() driverStep {
	return d.send(conversation.EventSpeechComplete, "spoken")
}

// CallerSilent: a silence window passed with no caller speech (EventSilence).
func (d *callDriver) CallerSilent() driverStep { return d.send(conversation.EventSilence, "silence") }

// CallerBargedIn: the caller talked over the agent (EventInterrupt, user).
func (d *callDriver) CallerBargedIn() driverStep {
	_, _ = d.deliver("driver", conversation.Event{
		Kind: conversation.EventInterrupt, Party: conversation.PartyCaller,
		Interruption: conversation.InterruptionUser, Reason: "barge_in",
	})
	return d.last()
}

// TurnTimedOut: a turn exceeded its budget (EventTimeout).
func (d *callDriver) TurnTimedOut() driverStep {
	return d.send(conversation.EventTimeout, "turn_timeout")
}

// ProviderFailed: a provider failed the turn (EventFault).
func (d *callDriver) ProviderFailed() driverStep { return d.send(conversation.EventFault, "provider") }

// CallerHungUp: the call ended (EventHangup).
func (d *callDriver) CallerHungUp() driverStep { return d.send(conversation.EventHangup, "hangup") }

// AfterReport delivers the lifecycle event a turn's report calls for: the
// mapping a future orchestrator must implement. It returns false, sending
// nothing, where no event is defined (see the responsibilities doc).
func (d *callDriver) AfterReport(r TurnReport) (driverStep, bool) {
	switch r.Outcome {
	case OutcomeCompleted:
		// Only a turn the engine planned left it waiting for speech-complete.
		// An empty recognition never reached it, and it would refuse (G10).
		if !r.Planned {
			return driverStep{}, false
		}
		return d.AnswerSpoken(), true
	case OutcomeInterrupted:
		// Not from the outcome: the barge-in must reach the engine from the
		// session's speaking -> interrupted state-change event, which is
		// published in transition order. The interrupted turn's outcome can
		// arrive after the caller's next turn has already been planned (G9),
		// and the engine would have dropped that turn as a backchannel.
		return driverStep{}, false
	case OutcomeTimeout:
		return d.TurnTimedOut(), true
	case OutcomeFailed:
		// A turn that failed before the engine planned (a recogniser fault)
		// left the engine listening; a fault event would strand it in its
		// error state (G8) for a caller it never heard.
		if !r.Planned {
			return driverStep{}, false
		}
		return d.ProviderFailed(), true
	default: // cancelled, denied: no lifecycle event is defined
		return driverStep{}, false
	}
}

func (d *callDriver) last() driverStep {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.log[len(d.log)-1]
}

func (d *callDriver) steps() []driverStep {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]driverStep(nil), d.log...)
}

func (d *callDriver) state() conversation.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conv.State()
}

// utterance is what the pipeline would send for a clear final transcript.
func utterance(text string) conversation.Event {
	return conversation.Event{
		Kind: conversation.EventUtterance, Party: conversation.PartyCaller,
		Utterance: conversation.Utterance{Text: text, ASRConfidence: 0.9},
	}
}

// wantStep checks one engine decision.
func wantStep(t *testing.T, label string, s driverStep, action conversation.Action, state conversation.State) {
	t.Helper()
	if s.Err != nil {
		t.Errorf("%s: the engine returned an error: %v", label, s.Err)
	}
	if s.Plan.Action != action || s.State != state {
		t.Errorf("%s: plan %v (%q), state %v; want %v, %v", label, s.Plan.Action, s.Plan.Reason, s.State, action, state)
	}
}

// The driver takes the real engine through a whole call, every lifecycle event
// in a state where the engine declares it.
func TestCallDriver_WholeCallLifecycleOnTheRealEngine(t *testing.T) {
	t.Parallel()
	d := newCallDriver(t)

	wantStep(t, "call answered", d.CallAnswered(), conversation.ActionRespond, conversation.StateGreeting)
	wantStep(t, "greeting spoken", d.GreetingSpoken(), conversation.ActionWait, conversation.StateListening)

	if _, err := d.Handle(utterance("check my balance")); err != nil {
		t.Fatalf("utterance: %v", err)
	}
	wantStep(t, "caller asks", d.last(), conversation.ActionRespond, conversation.StateSpeaking)
	wantStep(t, "answer spoken", d.AnswerSpoken(), conversation.ActionWait, conversation.StateListening)

	if _, err := d.Handle(utterance("and my last payment")); err != nil {
		t.Fatalf("utterance: %v", err)
	}
	wantStep(t, "barge-in while answering", d.CallerBargedIn(), conversation.ActionIgnore, conversation.StateListening)

	wantStep(t, "silence", d.CallerSilent(), conversation.ActionWait, conversation.StateWaiting)
	wantStep(t, "hang-up", d.CallerHungUp(), conversation.ActionEnd, conversation.StateEnded)

	steps := d.steps()
	for i := range steps {
		s := &steps[i]
		if s.Err != nil {
			t.Errorf("%v (%s) was refused: %v", s.Kind, s.Source, s.Err)
		}
	}
}

// Without the lifecycle the pipeline cannot supply, the engine never takes the
// caller's turn: this is why the driver exists.
func TestCallDriver_WithoutTheLifecycleTheCallerIsNotHeard(t *testing.T) {
	t.Parallel()
	d := newCallDriver(t)

	if _, err := d.Handle(utterance("check my balance")); err != nil {
		t.Fatalf("utterance: %v", err)
	}
	if s := d.last(); s.Plan.Action == conversation.ActionRespond || s.State != conversation.StateIdle {
		t.Errorf("before the call started the engine planned %v and moved to %v; want no response, still idle",
			s.Plan.Action, s.State)
	}

	d.CallAnswered()
	if _, err := d.Handle(utterance("check my balance")); err != nil {
		t.Fatalf("utterance: %v", err)
	}
	if s := d.last(); s.Plan.Action == conversation.ActionRespond {
		t.Errorf("during the greeting the engine answered (%q); it should queue the caller", s.Plan.Reason)
	}
}

// Timeouts and faults are declared from listening; each leaves the call in
// the engine's own terminal or error state.
func TestCallDriver_TimeoutAndFaultFromListening(t *testing.T) {
	t.Parallel()

	timeout := newCallDriver(t)
	timeout.CallAnswered()
	timeout.GreetingSpoken()
	wantStep(t, "timeout while listening", timeout.TurnTimedOut(), conversation.ActionEnd, conversation.StateTimeout)

	fault := newCallDriver(t)
	fault.CallAnswered()
	fault.GreetingSpoken()
	wantStep(t, "fault while listening", fault.ProviderFailed(), conversation.ActionWait, conversation.StateError)
}

// The pipeline's goroutine and the lifecycle's arrive concurrently; the driver
// serialises them, so the engine is never entered twice at once (run under
// -race).
func TestCallDriver_SerialisesPipelineAndLifecycle(t *testing.T) {
	t.Parallel()
	d := newCallDriver(t)
	d.CallAnswered()
	d.GreetingSpoken()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = d.Handle(utterance("check my balance"))
		}()
		go func() {
			defer wg.Done()
			d.AnswerSpoken()
		}()
	}
	wg.Wait()

	if got := len(d.steps()); got != 2+16 {
		t.Fatalf("the driver recorded %d steps, want 18", got)
	}
	// Every utterance and every "answer spoken" alternates the engine between
	// speaking and listening; whichever came last, it is in one of the two.
	if s := d.state(); s != conversation.StateListening && s != conversation.StateSpeaking {
		t.Errorf("the engine ended in %v, want listening or speaking", s)
	}
	// The interleaving here is random, so an "answer spoken" can arrive while
	// the engine is already listening, and the engine rightly refuses it: the
	// ORDER is the orchestrator's duty (it must send speech-complete only after
	// the answer it ends). What serialisation guarantees is that nothing is
	// lost or entered twice: an utterance is never refused, and only an
	// out-of-order speech-complete may be.
	steps := d.steps()
	for i := range steps {
		s := &steps[i]
		if s.Err != nil && s.Kind != conversation.EventSpeechComplete {
			t.Errorf("%v (%s) was refused under concurrency: %v", s.Kind, s.Source, s.Err)
		}
	}
}

// A recogniser fault is reported failed but unplanned: the driver sends the
// engine nothing, and the engine stays listening for the caller's next try.
func TestCallDriver_AnUnplannedFailureLeavesTheEngineListening(t *testing.T) {
	t.Parallel()
	d := newCallDriver(t)
	d.CallAnswered()
	d.GreetingSpoken()
	if _, sent := d.AfterReport(TurnReport{Outcome: OutcomeFailed, Reason: ReasonCrashed, Stage: StageRecognise}); sent {
		t.Fatal("a fault event was sent for a turn the engine never planned")
	}
	if s := d.state(); s != conversation.StateListening {
		t.Fatalf("after an unplanned failure the engine is in %v, want listening", s)
	}
	plan, err := d.Handle(utterance("what is my balance"))
	if err != nil || plan.Action != conversation.ActionRespond {
		t.Fatalf("the next utterance was planned %v (err %v), want respond", plan.Action, err)
	}
}
