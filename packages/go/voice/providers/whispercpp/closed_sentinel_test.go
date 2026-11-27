package whispercpp

import (
	"errors"
	"testing"

	media "github.com/callscreen/callscreen-platform/packages/go/media"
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

// After CloseSend a frame is refused as the closed session (VA-9 review L4),
// never written to the child's closed stdin.
func TestAFrameAfterTheAudioEndedIsRefusedAsClosed(t *testing.T) {
	t.Parallel()
	s := &stream{sentSend: true}
	if err := s.Write(media.Frame{}); !errors.Is(err, speech.ErrSpeechSessionClosed) {
		t.Errorf("Write after CloseSend = %v, want the closed session", err)
	}
}
