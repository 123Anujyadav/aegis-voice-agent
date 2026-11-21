package whispercli

import (
	"errors"
	"testing"

	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// A closed stream is the port's closed session (PROVIDER-CONTRACTS.md STT-P2 /
// TTS-P3). Reported as anything else, a frame or clause that reaches a stream
// closed during turn teardown would fail the whole call.
func TestErrClosedIsThePortsClosedSession(t *testing.T) {
	t.Parallel()
	if !errors.Is(ErrClosed, speech.ErrSpeechSessionClosed) {
		t.Fatal("ErrClosed is not speech.ErrSpeechSessionClosed")
	}
	if !errors.Is(ErrClosed, ErrClosed) {
		t.Fatal("ErrClosed no longer matches itself")
	}
}
