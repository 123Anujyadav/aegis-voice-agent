package voice

import (
	"context"
	"sync"
	"testing"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
)

// ---------------------------------------------------------------------------
// The History port: earlier exchanges reach the model (VA-5, continuity)
// ---------------------------------------------------------------------------

// capturingGenerator records what each generation was asked.
type capturingGenerator struct {
	inner *scriptedGenerator

	mu    sync.Mutex
	specs []rt.GenerateSpec
}

func (g *capturingGenerator) Generate(ctx context.Context, spec rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error) {
	g.mu.Lock()
	g.specs = append(g.specs, spec)
	g.mu.Unlock()
	return g.inner.Generate(ctx, spec, sinks...)
}

func (g *capturingGenerator) last(t *testing.T) rt.GenerateSpec {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.specs) == 0 {
		t.Fatal("no generation was asked for")
	}
	return g.specs[len(g.specs)-1]
}

func runWithHistory(t *testing.T, history func() []rt.Message) *capturingGenerator {
	t.Helper()
	h := newHarness(t, harnessOpts{})
	gen := &capturingGenerator{inner: h.gen}
	cfg := h.pipeline.cfg
	cfg.Generator = gen
	cfg.History = history
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
	if err := p.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = p.Disconnect() })
	h.feed(t, 4)
	h.obs.waitTurn(t, 20*time.Second)
	return gen
}

// Without a History port the model sees the current utterance alone, as before.
func TestHistory_AbsentSendsTheUtteranceAlone(t *testing.T) {
	t.Parallel()
	spec := runWithHistory(t, nil).last(t)
	if len(spec.Messages) != 1 || spec.Messages[0].Role != rt.RoleUser ||
		spec.Messages[0].Content != "I would like to check my balance" {
		t.Fatalf("the model was sent %+v, want the current utterance alone", spec.Messages)
	}
}

// With one, the earlier exchanges come first, in order, then the utterance.
func TestHistory_EarlierExchangesPrecedeTheUtterance(t *testing.T) {
	t.Parallel()
	// Spare capacity, so a pipeline that appended in place would be caught.
	earlier := make([]rt.Message, 2, 8)
	earlier[0] = rt.Message{Role: rt.RoleUser, Content: "test placeholder question"}
	earlier[1] = rt.Message{Role: rt.RoleAssistant, Content: "test placeholder answer"}
	spec := runWithHistory(t, func() []rt.Message { return earlier }).last(t)
	if len(spec.Messages) != 3 {
		t.Fatalf("the model was sent %d messages, want 3: %+v", len(spec.Messages), spec.Messages)
	}
	for i := range earlier {
		if spec.Messages[i].Role != earlier[i].Role || spec.Messages[i].Content != earlier[i].Content {
			t.Errorf("message %d is %+v, want %+v", i, spec.Messages[i], earlier[i])
		}
	}
	if last := spec.Messages[2]; last.Role != rt.RoleUser || last.Content != "I would like to check my balance" {
		t.Errorf("the last message is %+v, want the current utterance", last)
	}
	// The pipeline appended to its own copy, never into the port's slice.
	if spare := earlier[:3][2]; spare.Role != "" || spare.Content != "" {
		t.Errorf("the pipeline wrote into the History port's slice: %+v", spare)
	}
}
