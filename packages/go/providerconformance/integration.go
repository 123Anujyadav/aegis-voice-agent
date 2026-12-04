package providerconformance

import (
	"context"
	"errors"
	"fmt"
	"testing"

	media "github.com/callscreen/callscreen-platform/packages/go/media"
	"github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// The voice pipeline's integration profile (VA-7)
// ---------------------------------------------------------------------------
//
// What the voice pipeline relies on beyond the ports' own documentation,
// stated as numbered requirements in docs/voice/PROVIDER-CONTRACTS.md and
// quoted by each check. An adapter that passes RunSTT / RunTTS but not these
// works with the port and misbehaves in the pipeline: a closed stream that
// returns the wrong error fails a whole call instead of one frame.

// errHasErr is the optional failure report the whisper and piper adapters
// implement, and the pipeline reads (G10).
type errHasErr interface{ Err() error }

// RunSTTIntegration runs the STT integration-profile checks as subtests.
func RunSTTIntegration(t *testing.T, s STTSubject) {
	t.Helper()
	run(t, STTIntegrationChecks(t, s))
}

// STTIntegrationChecks returns the STT integration-profile checks for s.
func STTIntegrationChecks(t *testing.T, s STTSubject) []Check {
	c := sttSuite{t: t, s: s, frames: max(s.Frames, 3), bound: bound(s.Bound)}
	return []Check{
		{
			"a cancelled context does not hold OpenSTT",
			"OpenSTT returns promptly when its context is already cancelled (STT-P1).", c.cancelledContext,
		},
		{
			"write after close reports a closed session",
			"Write after Close returns ErrSpeechSessionClosed (or ErrSTTCancelled), and does not block (STT-P2).",
			c.writeAfterClose,
		},
		{
			"err is nil after a normal end",
			"If the stream has an Err() error method, it returns nil after a normal end (STT-P3).", c.errNilAfterEnd,
		},
		{
			"every segment carries the stream's session and turn",
			"Every segment is stamped with the Session and Turn of the STTConfig its stream was opened with (STT-P5).",
			c.segmentsStamped,
		},
	}
}

func (c sttSuite) segmentsStamped() (err error) {
	cfg := c.s.Config()
	st, err := c.s.New(c.t).OpenSTT(context.Background(), cfg)
	if err != nil {
		return fmt.Errorf("OpenSTT with a valid config: %w", err)
	}
	defer func() { err = closeReporting(st, err) }()
	if werr := c.write(st); werr != nil {
		return werr
	}
	if cerr := st.CloseSend(); cerr != nil {
		return fmt.Errorf("CloseSend: %w", cerr)
	}
	segs, err := collect(st.Results(), c.bound)
	if err != nil {
		return err
	}
	for i := range segs {
		if segs[i].Session != cfg.Session || segs[i].Turn != cfg.Turn {
			return fmt.Errorf("segment %d is stamped %s/%s, the stream was opened for %s/%s",
				i, segs[i].Session, segs[i].Turn, cfg.Session, cfg.Turn)
		}
	}
	return nil
}

func (c sttSuite) cancelledContext() error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var st speech.STTStream
	var err error
	if !within(c.bound, func() { st, err = c.s.New(c.t).OpenSTT(ctx, c.s.Config()) }) {
		return fmt.Errorf("OpenSTT with a cancelled context did not return within %v", c.bound)
	}
	if err == nil {
		_ = st.Close() //nolint:errcheck // only how promptly OpenSTT returned is checked here
	}
	return nil
}

func (c sttSuite) writeAfterClose() error {
	st, err := c.open()
	if err != nil {
		return err
	}
	if cerr := st.Close(); cerr != nil {
		return fmt.Errorf("Close: %w", cerr)
	}
	format := c.s.Config().Format
	var werr error
	if !within(c.bound, func() { werr = st.Write(frameOf(format)) }) {
		return fmt.Errorf("Write after Close blocked for more than %v", c.bound)
	}
	if !errors.Is(werr, speech.ErrSpeechSessionClosed) && !errors.Is(werr, speech.ErrSTTCancelled) {
		return fmt.Errorf("Write after Close returned %s, not ErrSpeechSessionClosed or ErrSTTCancelled", describe(werr))
	}
	return nil
}

func (c sttSuite) errNilAfterEnd() error {
	st, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() //nolint:errcheck // Close is checked elsewhere
	if werr := c.write(st); werr != nil {
		return werr
	}
	if cerr := st.CloseSend(); cerr != nil {
		return fmt.Errorf("CloseSend: %w", cerr)
	}
	if derr := drain(st.Results(), c.bound); derr != nil {
		return derr
	}
	if e, ok := st.(errHasErr); ok {
		if rerr := e.Err(); rerr != nil {
			return fmt.Errorf("Err after a normal end is %w", rerr)
		}
	}
	return nil
}

// RunTTSIntegration runs the TTS integration-profile checks as subtests.
func RunTTSIntegration(t *testing.T, s TTSSubject) {
	t.Helper()
	run(t, TTSIntegrationChecks(t, s))
}

// TTSIntegrationChecks returns the TTS integration-profile checks for s.
func TTSIntegrationChecks(t *testing.T, s TTSSubject) []Check {
	c := ttsSuite{t: t, s: s, bound: bound(s.Bound)}
	return []Check{
		{"frames are in the configured format", "Every frame is in the configured Format (TTS-P1).", c.framesInFormat},
		{
			"synthesize returns promptly",
			"Synthesize returns promptly: success, ErrBackpressure when busy, or an error; it never blocks indefinitely (TTS-P2).",
			c.synthesizePromptly,
		},
		{
			"synthesize after close reports a closed session",
			"Synthesize after Close returns ErrSpeechSessionClosed (or ErrTTSCancelled) (TTS-P3).", c.synthesizeAfterClose,
		},
		{
			"a cancelled context does not hold OpenTTS",
			"OpenTTS returns promptly when its context is already cancelled (TTS-P4).", c.cancelledContext,
		},
		{
			"err is nil after a normal end",
			"If the stream has an Err() error method, it returns nil after a normal end (TTS-P5).", c.errNilAfterEnd,
		},
	}
}

func (c ttsSuite) framesInFormat() (err error) {
	st, err := c.open()
	if err != nil {
		return err
	}
	defer func() { err = closeReporting(st, err) }()
	got, aerr := c.audioAfterEnd(st, 2)
	if aerr != nil {
		return aerr
	}
	want := c.s.Config().Format
	for i := range got {
		if got[i].Format != want {
			return fmt.Errorf("frame %d is %v, the config asked for %v", i, got[i].Format, want)
		}
	}
	return nil
}

func (c ttsSuite) synthesizePromptly() (err error) {
	st, err := c.open()
	if err != nil {
		return err
	}
	defer func() { err = closeReporting(st, err) }()
	for i := uint64(0); i < 8; i++ {
		var serr error
		chunk := speech.Chunk{Sequence: i, Text: "Hello.", Terminator: '.'}
		if !within(c.bound, func() { serr = st.Synthesize(chunk) }) {
			return fmt.Errorf("Synthesize %d blocked for more than %v", i, c.bound)
		}
		_ = serr // success, backpressure or an error: all are prompt answers
	}
	return nil
}

func (c ttsSuite) synthesizeAfterClose() error {
	st, err := c.open()
	if err != nil {
		return err
	}
	if cerr := st.Close(); cerr != nil {
		return fmt.Errorf("Close: %w", cerr)
	}
	var serr error
	if !within(c.bound, func() { serr = st.Synthesize(speech.Chunk{Text: "Hello.", Terminator: '.'}) }) {
		return fmt.Errorf("Synthesize after Close blocked for more than %v", c.bound)
	}
	if !errors.Is(serr, speech.ErrSpeechSessionClosed) && !errors.Is(serr, speech.ErrTTSCancelled) {
		return fmt.Errorf("Synthesize after Close returned %s, not ErrSpeechSessionClosed or ErrTTSCancelled", describe(serr))
	}
	return nil
}

func (c ttsSuite) cancelledContext() error {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var st speech.TTSStream
	var err error
	if !within(c.bound, func() { st, err = c.s.New(c.t).OpenTTS(ctx, c.s.Config()) }) {
		return fmt.Errorf("OpenTTS with a cancelled context did not return within %v", c.bound)
	}
	if err == nil {
		_ = st.Close() //nolint:errcheck // only how promptly OpenTTS returned is checked here
	}
	return nil
}

func (c ttsSuite) errNilAfterEnd() error {
	st, err := c.open()
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() //nolint:errcheck // Close is checked elsewhere
	if _, aerr := c.audioAfterEnd(st, 1); aerr != nil {
		return aerr
	}
	if e, ok := st.(errHasErr); ok {
		if rerr := e.Err(); rerr != nil {
			return fmt.Errorf("Err after a normal end is %w", rerr)
		}
	}
	return nil
}

// describe names an error for a failure message, including none: "%w" of a
// nil error prints as "%!w(<nil>)".
func describe(err error) string {
	if err == nil {
		return "nil"
	}
	return fmt.Sprintf("%q", err.Error())
}

// frameOf is one 20 ms frame of silence in the format.
func frameOf(format media.AudioFormat) media.Frame {
	size := format.BytesFor(frameDuration)
	if size <= 0 {
		size = 320
	}
	return media.Frame{Format: format, Payload: make([]byte, size)}
}
