package voice

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// G1: the recogniser's confidence reaches the conversation engine, with an
// unknown confidence kept distinct from a genuine zero (confidence.go).

func TestASRConfidence_Mapping(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		in   float64
		want float64
	}{
		{"a confident transcript passes through", 0.9, 0.9},
		{"a genuine zero stays zero", 0, 0},
		{"the top of the range passes through", 1, 1},
		{"a value under the engine's noise threshold passes through", 0.2, 0.2},
		{"unknown does not become zero: the noise gate is not applied", speech.ConfidenceUnknown, confidenceUnknownToEngine},
		{"above the range is not evidence of clear speech", 1.5, 0},
		{"a negative value other than unknown is not evidence", -0.5, 0},
		{"NaN is not evidence", math.NaN(), 0},
	} {
		if got := asrConfidence(c.in); got != c.want {
			t.Errorf("%s: asrConfidence(%v) = %v, want %v", c.name, c.in, got, c.want)
		}
	}
	if confidenceUnknownToEngine == 0 {
		t.Fatal("unknown confidence maps to zero, which the engine treats as noise")
	}
}

// capturingPlanner records every event and returns a fixed respond plan, or
// delegates to an inner planner when one is set.
type capturingPlanner struct {
	inner Planner

	mu     sync.Mutex
	events []conversation.Event
	plans  []conversation.Plan
}

func (c *capturingPlanner) Handle(e conversation.Event) (conversation.Plan, error) {
	plan := conversation.Plan{Action: conversation.ActionRespond, Reason: "test"}
	var err error
	if c.inner != nil {
		plan, err = c.inner.Handle(e)
	}
	c.mu.Lock()
	c.events = append(c.events, e)
	c.plans = append(c.plans, plan)
	c.mu.Unlock()
	return plan, err
}

func (c *capturingPlanner) snapshot() ([]conversation.Event, []conversation.Plan) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]conversation.Event(nil), c.events...), append([]conversation.Plan(nil), c.plans...)
}

// finalSegments is one partial and one final with the given final confidence.
func finalSegments(text string, confidence float64) []speech.TranscriptSegment {
	return []speech.TranscriptSegment{
		{Segment: speech.SegmentID("seg-p"), Sequence: 0, Text: "I would", IsFinal: false, Confidence: speech.ConfidenceUnknown},
		{Segment: speech.SegmentID("seg-f"), Sequence: 1, Text: text, IsFinal: true, Confidence: confidence},
	}
}

// withPlanner rebuilds h's pipeline with planner in place of the scripted one,
// the way newBargeHarness swaps its seams: the registry, providers, FSM and
// metrics are reused unchanged.
func withPlanner(t *testing.T, h *harness, planner Planner) {
	t.Helper()
	cfg := h.pipeline.cfg
	cfg.Planner = planner
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	h.planner = nil
}

func TestPipeline_TranscriptConfidenceReachesTheEngine(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		in   float64
		want float64
	}{
		{"reported", 0.87, 0.87},
		{"genuine zero", 0, 0},
		{"unknown", speech.ConfidenceUnknown, confidenceUnknownToEngine},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, harnessOpts{segments: finalSegments("check my balance", c.in)})
			planner := &capturingPlanner{}
			withPlanner(t, h, planner)
			if err := h.pipeline.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = h.pipeline.Disconnect() }()
			h.feed(t, 4)
			h.obs.waitTurn(t, 10*time.Second)

			events, _ := planner.snapshot()
			if len(events) != 1 {
				t.Fatalf("the planner saw %d events, want 1", len(events))
			}
			u := events[0].Utterance
			if u.Text != "check my balance" {
				t.Errorf("utterance text = %q, want the final transcript", u.Text)
			}
			if u.ASRConfidence != c.want {
				t.Errorf("ASRConfidence = %v, want %v", u.ASRConfidence, c.want)
			}
		})
	}
}

// fixedClassifier is a deterministic stand-in for the intent classifier the
// voice service wires (voiceintel): every utterance is check_balance at 0.95.
type fixedClassifier struct{}

func (fixedClassifier) Classify(conversation.Utterance, conversation.Expectation) ([]conversation.Candidate, []conversation.Slot, error) {
	return []conversation.Candidate{{Name: "check_balance", Confidence: 0.95}}, nil, nil
}

// startedConversation is the REAL conversation engine with the deterministic
// classifier, past its greeting and waiting for the caller. The pipeline does
// not send call start or greeting completion itself (G2); the test plays that
// layer.
func startedConversation(t *testing.T) *conversation.Conversation {
	t.Helper()
	eng, err := conversation.NewEngine(conversation.DefaultConfig(), conversation.WithClassifier(fixedClassifier{}))
	if err != nil {
		t.Fatalf("conversation.NewEngine: %v", err)
	}
	conv, err := eng.Begin(conversation.ConversationID("conv-test"), "")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	for _, k := range []conversation.EventKind{conversation.EventStart, conversation.EventGreetingComplete} {
		if _, err := conv.Handle(conversation.Event{Kind: k}); err != nil {
			t.Fatalf("%v: %v", k, err)
		}
	}
	if conv.State() != conversation.StateListening {
		t.Fatalf("conversation is in %v after its greeting, want listening", conv.State())
	}
	return conv
}

// The regression G1 fixes, end to end: a clear transcript through the pipeline
// reaches the REAL engine with its confidence, the engine plans a response, and
// the caller is answered. A genuine zero is still noise: a clarification, and
// no speech on this path.
func TestPipeline_RealEngineAnswersAConfidentCaller(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name       string
		confidence float64
		action     conversation.Action
		spoken     bool
	}{
		{"confident", 0.9, conversation.ActionRespond, true},
		{"unknown confidence", speech.ConfidenceUnknown, conversation.ActionRespond, true},
		{"genuine zero is noise", 0, conversation.ActionClarify, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, harnessOpts{segments: finalSegments("I would like to check my balance", c.confidence)})
			planner := &capturingPlanner{inner: startedConversation(t)}
			withPlanner(t, h, planner)
			if err := h.pipeline.Start(context.Background()); err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = h.pipeline.Disconnect() }()
			h.feed(t, 4)
			h.obs.waitTurn(t, 10*time.Second)

			_, plans := planner.snapshot()
			if len(plans) != 1 || plans[0].Action != c.action {
				t.Fatalf("the engine planned %+v, want one %v plan", plans, c.action)
			}
			if spoke := len(h.tts.submissions()) > 0; spoke != c.spoken {
				t.Errorf("caller answered = %v, want %v (outcome %s)", spoke, c.spoken, h.obs.outcome)
			}
			if h.fsm.Terminal() {
				t.Errorf("one turn ended the call (state %s)", h.fsm.State())
			}
		})
	}
}
