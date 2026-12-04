package voicesession

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/media"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// The fake carrier: a TEST-ONLY CallLeg that keeps the whole call-control
// contract (docs/voice/CALL-CONTROL-CONTRACT.md). It lives in a _test.go file,
// has no network code and cannot place or receive a telephone call. It never
// writes audio anywhere (C10).
// ---------------------------------------------------------------------------

var errLegEnded = errors.New("fake carrier: the leg has ended")

type fakeCarrier struct {
	answered chan struct{}
	hungUp   chan struct{}
	frames   chan media.Frame

	mu       sync.Mutex
	live     bool // answered and not ended: caller frames may flow (C3)
	ended    bool
	seq      uint64
	released atomic.Int32
	dropped  atomic.Int32 // caller frames the session was too far behind to take (C6)

	answerOnce, hangOnce, endOnce sync.Once

	out *carrierEar
}

func newFakeCarrier() *fakeCarrier {
	c := &fakeCarrier{
		answered: make(chan struct{}), hungUp: make(chan struct{}),
		frames: make(chan media.Frame, 256),
	}
	c.out = &carrierEar{leg: c}
	return c
}

// ---- the CallLeg the session sees ------------------------------------------

func (c *fakeCarrier) Answered() <-chan struct{}  { return c.answered }
func (c *fakeCarrier) HungUp() <-chan struct{}    { return c.hungUp }
func (c *fakeCarrier) Frames() <-chan media.Frame { return c.frames }
func (c *fakeCarrier) Output() voice.FrameSink    { return c.out }

// Release ends the media both ways (C8); repeating it is harmless.
func (c *fakeCarrier) Release() error {
	c.released.Add(1)
	c.endMedia()
	return nil
}

// ---- the carrier side the test drives --------------------------------------

// answer connects the caller (C1). A leg that has already ended is never
// answered: Answered closes only when media can flow.
func (c *fakeCarrier) answer() {
	c.answerOnce.Do(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.ended {
			return
		}
		c.live = true
		close(c.answered)
	})
}

// hangUp is the caller hanging up: HungUp closes first, then the media ends
// (C9).
func (c *fakeCarrier) hangUp() {
	c.hangOnce.Do(func() { close(c.hungUp) })
	c.endMedia()
}

func (c *fakeCarrier) endMedia() {
	c.endOnce.Do(func() {
		c.mu.Lock()
		c.ended, c.live = true, false
		close(c.frames) // C4; under mu, so no send races the close
		c.mu.Unlock()
	})
}

// send offers n frames of caller audio, never blocking (C6). It returns how
// many were accepted; none are before answer or after the end (C3).
func (c *fakeCarrier) send(n int) int {
	accepted := 0
	for i := 0; i < n; i++ {
		c.mu.Lock()
		if !c.live {
			c.mu.Unlock()
			return accepted
		}
		c.seq++
		f := media.Frame{Sequence: c.seq, Format: format, Payload: make([]byte, format.BytesFor(20*time.Millisecond))}
		select {
		case c.frames <- f:
			accepted++
		default:
			c.dropped.Add(1)
		}
		c.mu.Unlock()
	}
	return accepted
}

func (c *fakeCarrier) isEnded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}

// carrierEar is the caller's side of the agent's audio.
type carrierEar struct {
	leg          *fakeCarrier
	heard        atomic.Int64
	afterEnd     atomic.Int64 // offered after the leg ended: refused (C7)
	beforeAnswer atomic.Int64 // offered before answer: the orchestrator promised none
	failNext     atomic.Int64 // refuse this many frames with a media fault (not a hang-up)
}

var errMediaFault = errors.New("fake carrier: the media leg faulted")

func (e *carrierEar) Deliver(ctx context.Context, _ media.Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.leg.isEnded() {
		e.afterEnd.Add(1)
		return errLegEnded
	}
	select {
	case <-e.leg.answered:
	default:
		e.beforeAnswer.Add(1)
		return errLegEnded
	}
	if e.failNext.Load() > 0 && e.failNext.Add(-1) >= 0 {
		return errMediaFault
	}
	e.heard.Add(1)
	return nil
}
