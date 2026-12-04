package process

import (
	"errors"
	"testing"
)

// A write after CloseStdin is refused, not a nil-pipe panic (VA-9 review L4):
// the recogniser's audio can end — at the endpoint or the recognition deadline
// — while a frame is on its way.
func TestProcess_AWriteAfterStdinClosedIsRefused(t *testing.T) {
	t.Parallel()
	p := &Process{started: true, exited: make(chan struct{})}
	if _, err := p.Write([]byte{0}); !errors.Is(err, ErrStdinClosed) {
		t.Errorf("Write after CloseStdin = %v, want ErrStdinClosed", err)
	}
}
