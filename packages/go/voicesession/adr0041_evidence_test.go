package voicesession

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	conversation "github.com/callscreen/callscreen-platform/packages/go/conversation"
	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// VA-10.6: ADR-0041 R1/R3 evidence. Two calls in one process.
//
// R1 asks whether one call's provider failure can take down unrelated calls in
// the same pod. This test runs two calls in one Manager: every answer on call A
// fails in synthesis until its fault budget ends it; call B, interleaved with
// A's faults, answers normally before and after A has ended.
//
// What it shows: a provider FAULT (an error from a port) is contained to its
// call. What it does not: a Go PANIC is not recovered anywhere in voice or
// voicesession, so a panic in any one call's code ends the whole process and
// every call in it (Go semantics). Local model binaries run as one child
// process per stream (voice/providers/process), so a crashing binary surfaces
// as a fault on its own stream. Both points are recorded in
// docs/voice/ADR-0041-TECHNICAL-EVIDENCE.md.
// ---------------------------------------------------------------------------

func TestEvidence_AFailingCallDoesNotDisturbAnotherInTheSameManager(t *testing.T) {
	t.Parallel()

	m, err := NewManager(4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	endA, endB := newEnded(), newEnded()

	cfgA, a := newCallConfig(t, callOpts{
		callID:      "call-failing",
		prompts:     testPrompts{PromptAnnouncement: true},
		faultBudget: 1,
		ttsFaults:   map[int]string{1: "crash", 2: "crash"},
	})
	cfgB, b := newCallConfig(t, callOpts{
		callID:  "call-healthy",
		prompts: testPrompts{PromptAnnouncement: true},
	})

	sA, err := m.Start(cfgA, endA.record)
	if err != nil {
		t.Fatalf("Start A: %v", err)
	}
	a.s = sA
	sB, err := m.Start(cfgB, endB.record)
	if err != nil {
		t.Fatalf("Start B: %v", err)
	}
	b.s = sB

	for _, c := range []*call{a, b} {
		c.leg.answer()
		waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })
		c.listening(t)
	}

	// B answers once, A fails once, B answers again, A fails again and ends,
	// and B answers a third time with A gone.
	answer := func(n int) {
		t.Helper()
		b.listening(t)
		waitFor(t, "B's engine to listen", func() bool { return b.conv.State() == conversation.StateListening })
		b.says(t)
		waitFor(t, "B's answer", func() bool { return len(b.gen.asked()) == n })
	}
	fail := func(n int) {
		t.Helper()
		a.listening(t)
		waitFor(t, "A's engine to listen", func() bool { return a.conv.State() == conversation.StateListening })
		a.says(t)
		// Pipeline().Err() keeps the first failure only, so after the first
		// fault this waits on the model having been asked again; the fault
		// budget ending the call is asserted below.
		waitFor(t, "A's next failing turn", func() bool { return a.s.Pipeline().Err() != nil && len(a.gen.asked()) == n })
	}

	answer(1)
	fail(1)
	answer(2)
	fail(2)

	sumA := endA.wait(t)
	if sumA.EndReason != EndFaultBudget {
		t.Fatalf("call A ended %q, want %q", sumA.EndReason, EndFaultBudget)
	}

	answer(3)
	if n := m.Active(); n != 1 {
		t.Errorf("%d live sessions after A ended, want 1 (B)", n)
	}

	b.leg.hangUp()
	sumB := endB.wait(t)
	if sumB.EndReason != EndCallEnded {
		t.Errorf("call B ended %q, want %q: A's faults reached it", sumB.EndReason, EndCallEnded)
	}
	if sumB.Faults != 0 {
		t.Errorf("call B recorded %d faults; A's faults reached it", sumB.Faults)
	}
	if got := len(b.gen.asked()); got != 3 {
		t.Errorf("call B's model was asked %d times, want 3", got)
	}
	if n := m.Active(); n != 0 {
		t.Errorf("%d live sessions after both calls ended, want 0", n)
	}
}

// TestEvidence_PerCallFootprintIsBoundedAndReleased measures what one live,
// answered call costs the session layer in goroutines and heap, and checks that
// all of it is returned when the calls end. It is ADR-0041 R1 capacity
// evidence ("sessions per pod"): orchestration overhead only. The stand-ins
// replace audio intelligence (measured separately at about 1.7 µs and zero
// allocations per frame, docs/audio-intelligence/PERFORMANCE.md) and every
// model and synthesiser, whose real cost is unmeasured.
func TestEvidence_PerCallFootprintIsBoundedAndReleased(t *testing.T) {
	// Not parallel: it measures process-wide goroutines and heap.
	const calls = 20

	settle := func() {
		for i := 0; i < 3; i++ {
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
		}
	}
	heap := func() uint64 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}

	m, err := NewManager(calls)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	// Every call's configuration and test stand-ins are built BEFORE the
	// baseline, so the figures below are what starting and answering the
	// calls cost, not the fixtures.
	type pending struct {
		cfg Config
		c   *call
	}
	built := make([]pending, 0, calls)
	for i := 0; i < calls; i++ {
		cfg, c := newCallConfig(t, callOpts{
			callID:  voice.CallID(fmt.Sprintf("call-footprint-%d", i)),
			prompts: testPrompts{PromptAnnouncement: true},
		})
		built = append(built, pending{cfg: cfg, c: c})
	}

	settle()
	g0, h0 := runtime.NumGoroutine(), heap()

	ended := newEnded()
	ended.ch = make(chan Summary, calls)
	live := make([]*call, 0, calls)
	for i, b := range built {
		s, err := m.Start(b.cfg, ended.record)
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		b.c.s = s
		b.c.leg.answer()
		live = append(live, b.c)
	}
	for _, c := range live {
		waitFor(t, "the engine to listen", func() bool { return c.conv.State() == conversation.StateListening })
		c.listening(t)
	}

	settle()
	g1, h1 := runtime.NumGoroutine(), heap()
	perCallG := float64(g1-g0) / calls
	var perCallH float64
	if h1 > h0 {
		perCallH = float64(h1-h0) / calls
	}

	for _, c := range live {
		c.leg.hangUp()
	}
	for range live {
		ended.wait(t)
	}

	// Everything a call started has stopped.
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > g0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if g2 := runtime.NumGoroutine(); g2 > g0 {
		t.Errorf("%d goroutines remain after all %d calls ended (%d before they started)", g2, calls, g0)
	}
	if perCallG > 16 {
		t.Errorf("each live call holds %.1f goroutines; the bound is 16", perCallG)
	}

	t.Logf("ADR-0041 R1 EVIDENCE: per-call footprint of the session layer, %d live answered calls\n"+
		"  goroutines per call: %.1f\n"+
		"  heap per call (after GC, approximate; test stand-ins excluded): %.0f bytes\n"+
		"  released after hang-up: every goroutine\n"+
		"  NOT included: real audio intelligence, models, synthesisers, network providers.",
		calls, perCallG, perCallH)
}
