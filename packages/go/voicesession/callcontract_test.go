package voicesession

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/media"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// The call-control contract (docs/voice/CALL-CONTROL-CONTRACT.md), checked
// against the fake carrier. The checks drive the fake's own carrier-side hooks
// (answer, hangUp, send); a real adapter, when one is authorised, needs the
// same checks driven through its own test seams.

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func drained(t *testing.T, frames <-chan media.Frame) (n int, closedCh bool) {
	t.Helper()
	for {
		select {
		case _, ok := <-frames:
			if !ok {
				return n, true
			}
			n++
		case <-time.After(50 * time.Millisecond):
			return n, false
		}
	}
}

func TestCallContract_NoAudioBeforeAnswer(t *testing.T) { // C1, C3
	t.Parallel()
	c := newFakeCarrier()
	if got := c.send(5); got != 0 {
		t.Errorf("%d caller frames accepted before answer", got)
	}
	if closed(c.Answered()) || closed(c.HungUp()) {
		t.Fatal("a new leg reported answered or hung up")
	}
	c.answer()
	c.answer() // at most once
	if !closed(c.Answered()) {
		t.Fatal("Answered did not close on answer")
	}
	if got := c.send(3); got != 3 {
		t.Errorf("%d of 3 frames accepted after answer", got)
	}
}

func TestCallContract_FramesAreTwentyMillisecondsInOrder(t *testing.T) { // C5
	t.Parallel()
	c := newFakeCarrier()
	c.answer()
	c.send(4)
	var last uint64
	for i := 0; i < 4; i++ {
		f := <-c.Frames()
		if f.Format != format || len(f.Payload) != format.BytesFor(20*time.Millisecond) {
			t.Fatalf("frame %d is not 20 ms of the session's format", i)
		}
		if f.Sequence <= last {
			t.Fatalf("sequence %d after %d", f.Sequence, last)
		}
		last = f.Sequence
	}
}

func TestCallContract_HangUpEndsTheMedia(t *testing.T) { // C2, C4, C7, C9
	t.Parallel()
	c := newFakeCarrier()
	c.answer()
	c.hangUp()
	c.hangUp() // at most once
	if !closed(c.HungUp()) {
		t.Fatal("HungUp did not close")
	}
	if _, isClosed := drained(t, c.Frames()); !isClosed {
		t.Fatal("Frames stayed open after hang-up")
	}
	if got := c.send(2); got != 0 {
		t.Errorf("%d frames accepted after hang-up", got)
	}
	err := c.Output().Deliver(context.Background(), media.Frame{Format: format})
	if !errors.Is(err, errLegEnded) {
		t.Errorf("Deliver after hang-up returned %v, want a refusal", err)
	}
}

func TestCallContract_HangUpBeforeAnswer(t *testing.T) { // C2
	t.Parallel()
	c := newFakeCarrier()
	c.hangUp()
	if !closed(c.HungUp()) || closed(c.Answered()) {
		t.Fatal("hang-up before answer must close HungUp only")
	}
	c.answer()
	if closed(c.Answered()) {
		t.Error("Answered closed on a leg that had already ended (C1: only when media can flow)")
	}
	if got := c.send(1); got != 0 {
		t.Error("audio flowed on a leg answered after it hung up")
	}
}

func TestCallContract_ReleaseIsIdempotentAndEndsMedia(t *testing.T) { // C8
	t.Parallel()
	c := newFakeCarrier()
	c.answer()
	if err := c.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := c.Release(); err != nil {
		t.Fatalf("a second Release: %v", err)
	}
	if _, isClosed := drained(t, c.Frames()); !isClosed {
		t.Fatal("Frames stayed open after Release")
	}
	if closed(c.HungUp()) {
		t.Error("Release closed HungUp: this side hung up, the far end did not")
	}
	if err := c.Output().Deliver(context.Background(), media.Frame{Format: format}); err == nil {
		t.Error("Deliver after Release accepted a frame")
	}
}

func TestCallContract_DeliverHonoursItsContext(t *testing.T) { // C7
	t.Parallel()
	c := newFakeCarrier()
	c.answer()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Output().Deliver(ctx, media.Frame{Format: format}); !errors.Is(err, context.Canceled) {
		t.Errorf("Deliver on a done context returned %v", err)
	}
}

func TestCallContract_CallerAudioNeverBlocks(t *testing.T) { // C6
	t.Parallel()
	c := newFakeCarrier()
	c.answer()
	done := make(chan int)
	go func() { done <- c.send(1000) }() // nobody reads Frames
	select {
	case got := <-done:
		if got+int(c.dropped.Load()) != 1000 {
			t.Errorf("%d accepted + %d dropped != 1000", got, c.dropped.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sending caller audio blocked on a session that was not reading")
	}
}

// Compile-time proof that the fake carrier is a CallLeg.
var _ CallLeg = (*fakeCarrier)(nil)

// Compile-time proof that its ear is a FrameSink.
var _ voice.FrameSink = (*carrierEar)(nil)
