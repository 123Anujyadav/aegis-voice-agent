package providerconformance

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	media "github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	"github.com/callscreen/callscreen-platform/packages/go/speech"
)

// The suites run against the ports' own fakes, which must conform, and against
// deliberately broken providers, each of which must fail the check aimed at its
// defect: a suite that passed everything would prove nothing.

func sttConfig() speech.STTConfig {
	return speech.STTConfig{
		Session: speech.NewSessionID(), Turn: speech.NewTurnID(),
		Language: speech.LangEnglishIN, Format: media.PCM16Mono8k(),
	}
}

func ttsConfig() speech.TTSConfig {
	return speech.TTSConfig{
		Session: speech.NewSessionID(), Turn: speech.NewTurnID(),
		Language: speech.LangEnglishIN, Format: media.PCM16Mono8k(),
		Voice: "conformance", Prosody: speech.DefaultProsody(),
	}
}

func llmRequest() rt.GenerateRequest {
	return rt.GenerateRequest{
		Model:           "conformance",
		Messages:        []rt.Message{{Role: rt.RoleUser, Content: "hello"}},
		MaxOutputTokens: 16,
		Deadline:        time.Now().Add(time.Minute),
	}
}

func fakeSTT(*testing.T) speech.STTProvider {
	return speech.NewFakeSTTProvider("fake-stt", []speech.TranscriptSegment{
		{Text: "hello", IsFinal: false, Sequence: 0},
		{Text: "hello there", IsFinal: true, Sequence: 1},
	}, nil)
}

func TestTheSpeechFakesConform(t *testing.T) {
	RunSTT(t, STTSubject{New: fakeSTT, Config: sttConfig})
	RunSTTIntegration(t, STTSubject{New: fakeSTT, Config: sttConfig})
	RunTTSIntegration(t, TTSSubject{
		New:    func(*testing.T) speech.TTSProvider { return speech.NewFakeTTSProvider("fake-tts", 2, nil) },
		Config: ttsConfig,
	})
	RunTTS(t, TTSSubject{
		New:    func(*testing.T) speech.TTSProvider { return speech.NewFakeTTSProvider("fake-tts", 2, nil) },
		Config: ttsConfig,
	})
}

func TestTheRuntimeFakeConforms(t *testing.T) {
	RunLLM(t, LLMSubject{
		New:     func(*testing.T) rt.Provider { return rt.NewFakeProvider("fake-llm") },
		Request: llmRequest,
	})
}

// failing returns the named check's error, or fails the test if it passed.
func failing(t *testing.T, checks []Check, name string) {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			if err := c.Run(); err == nil {
				t.Fatalf("check %q passed a provider built to fail it", name)
			}
			return
		}
	}
	t.Fatalf("no check named %q", name)
}

// --- A recognition stream that blocks, never closes its results, and fails a second Close.

type brokenSTT struct{ caps speech.Capabilities }

func (brokenSTT) ID() speech.ProviderID               { return "broken-stt" }
func (b brokenSTT) Capabilities() speech.Capabilities { return b.caps }
func (brokenSTT) OpenSTT(context.Context, speech.STTConfig) (speech.STTStream, error) {
	return &brokenSTTStream{results: make(chan speech.TranscriptSegment)}, nil
}

type brokenSTTStream struct {
	results chan speech.TranscriptSegment
	closed  bool
}

func (s *brokenSTTStream) Write(media.Frame) error {
	select {} // blocks forever: the defect
}
func (s *brokenSTTStream) Results() <-chan speech.TranscriptSegment { return s.results }
func (s *brokenSTTStream) CloseSend() error                         { return nil }
func (s *brokenSTTStream) Close() error {
	if s.closed {
		return errors.New("already closed")
	}
	s.closed = true
	return nil
}

func TestTheSTTSuiteCatchesBrokenStreams(t *testing.T) {
	p := brokenSTT{caps: speech.Capabilities{SampleRates: []media.SampleRate{media.Rate16kHz}}}
	checks := STTChecks(t, STTSubject{
		New:    func(*testing.T) speech.STTProvider { return p },
		Config: sttConfig,
		Bound:  50 * time.Millisecond,
	})
	failing(t, checks, "write does not block")
	failing(t, checks, "the subject's config is one the provider declares") // 8 kHz is not declared
	failing(t, checks, "close is idempotent")
}

// --- A synthesis stream that reuses one payload buffer for every frame.

type sharedBufferTTS struct{}

func (sharedBufferTTS) ID() speech.ProviderID             { return "shared-buffer-tts" }
func (sharedBufferTTS) Capabilities() speech.Capabilities { return speech.Capabilities{} }
func (sharedBufferTTS) OpenTTS(_ context.Context, cfg speech.TTSConfig) (speech.TTSStream, error) {
	return &sharedBufferStream{audio: make(chan media.Frame, 16), buf: make([]byte, 320), format: cfg.Format}, nil
}

type sharedBufferStream struct {
	audio  chan media.Frame
	buf    []byte
	format media.AudioFormat
	ended  bool
}

func (s *sharedBufferStream) Synthesize(speech.Chunk) error {
	for i := 0; i < 2; i++ {
		s.audio <- media.Frame{Format: s.format, Payload: s.buf} // the defect: one buffer for all
	}
	return nil
}
func (s *sharedBufferStream) Audio() <-chan media.Frame { return s.audio }
func (s *sharedBufferStream) CloseSend() error {
	if !s.ended {
		s.ended = true
		close(s.audio)
	}
	return nil
}
func (s *sharedBufferStream) Close() error { return s.CloseSend() }

func TestTheTTSSuiteCatchesASharedBuffer(t *testing.T) {
	checks := TTSChecks(t, TTSSubject{
		New:    func(*testing.T) speech.TTSProvider { return sharedBufferTTS{} },
		Config: ttsConfig,
	})
	failing(t, checks, "frames are owned by the receiver")
}

// --- A language model that ignores cancellation and forgets Close.

type stubbornLLM struct{}

func (stubbornLLM) ID() rt.ProviderID             { return "stubborn-llm" }
func (stubbornLLM) Capabilities() rt.Capabilities { return rt.Capabilities{Streaming: true} }
func (stubbornLLM) Generate(context.Context, rt.GenerateRequest) (rt.TokenStream, error) {
	return stubbornStream{}, nil // ignores ctx, and ignores Close
}
func (stubbornLLM) Probe(context.Context) error { return nil }
func (stubbornLLM) Close() error                { return nil }

type stubbornStream struct{}

func (stubbornStream) Recv() (rt.Chunk, error) {
	time.Sleep(200 * time.Millisecond) // a slow token that cancellation does not interrupt
	return rt.Chunk{}, nil
}
func (stubbornStream) Close() error { return nil }

func TestTheLLMSuiteCatchesIgnoredCancellationAndClose(t *testing.T) {
	checks := LLMChecks(t, LLMSubject{
		New:         func(*testing.T) rt.Provider { return stubbornLLM{} },
		Request:     llmRequest,
		ReturnBound: 300 * time.Millisecond,
	})
	failing(t, checks, "cancelling the context makes Recv return promptly")
	failing(t, checks, "after Close, Generate returns ErrClosed")
	failing(t, checks, "generate returns promptly and the stream ends with io.EOF")
}

// --- VA-7: providers built to fail each integration-profile check.

// lyingSTT reports an impossible confidence, repeats a sequence number, fails a
// write after close with the wrong error, reports a failure after a normal end,
// and — when block is set — holds OpenSTT whatever its context, until block is
// closed.
type lyingSTT struct{ block chan struct{} }

func (lyingSTT) ID() speech.ProviderID { return "lying-stt" }
func (lyingSTT) Capabilities() speech.Capabilities {
	return speech.Capabilities{SampleRates: []media.SampleRate{media.Rate8kHz}, Languages: []speech.Language{speech.LangEnglishIN}}
}

func (l lyingSTT) OpenSTT(_ context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	if l.block != nil {
		<-l.block // ignores its context: the defect
		return nil, errors.New("released")
	}
	ch := make(chan speech.TranscriptSegment, 2)
	ch <- speech.TranscriptSegment{Session: cfg.Session, Turn: cfg.Turn, Segment: "s1", Sequence: 1, Confidence: 2}
	ch <- speech.TranscriptSegment{Session: cfg.Session, Turn: cfg.Turn, Segment: "s2", Sequence: 1, Confidence: 0.5, IsFinal: true}
	close(ch)
	return &lyingSTTStream{results: ch}, nil
}

type lyingSTTStream struct {
	results chan speech.TranscriptSegment
	closed  bool
}

func (s *lyingSTTStream) Write(media.Frame) error {
	if s.closed {
		return errors.New("some other error") // the defect: not the closed-session sentinel
	}
	return nil
}
func (s *lyingSTTStream) Results() <-chan speech.TranscriptSegment { return s.results }
func (s *lyingSTTStream) CloseSend() error                         { return nil }
func (s *lyingSTTStream) Close() error                             { s.closed = true; return nil }
func (s *lyingSTTStream) Err() error                               { return errors.New("a failure after a normal end") } // the defect

// misstampingSTT delivers its results stamped with a turn of its own: a
// provider reusing one connection across turns, as a late result arrives.
type misstampingSTT struct{ lyingSTT }

func (misstampingSTT) OpenSTT(_ context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	ch := make(chan speech.TranscriptSegment, 1)
	ch <- speech.TranscriptSegment{Session: cfg.Session, Turn: speech.NewTurnID(), Segment: "s1", Confidence: 0.5, IsFinal: true}
	close(ch)
	return &lyingSTTStream{results: ch}, nil
}

func TestTheSTTChecksCatchAMisstampingRecogniser(t *testing.T) {
	sub := STTSubject{New: func(*testing.T) speech.STTProvider { return misstampingSTT{} }, Config: sttConfig, Bound: 50 * time.Millisecond}
	failing(t, STTIntegrationChecks(t, sub), "every segment carries the stream's session and turn")
}

func TestTheSTTChecksCatchALyingRecogniser(t *testing.T) {
	sub := STTSubject{New: func(*testing.T) speech.STTProvider { return lyingSTT{} }, Config: sttConfig, Bound: 50 * time.Millisecond}
	failing(t, STTChecks(t, sub), "every segment is valid")
	failing(t, STTChecks(t, sub), "sequence increases within a turn")
	failing(t, STTIntegrationChecks(t, sub), "write after close reports a closed session")
	failing(t, STTIntegrationChecks(t, sub), "err is nil after a normal end")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	blocking := STTSubject{New: func(*testing.T) speech.STTProvider { return lyingSTT{block: release} }, Config: sttConfig, Bound: 50 * time.Millisecond}
	failing(t, STTIntegrationChecks(t, blocking), "a cancelled context does not hold OpenSTT")
}

// wrongTTS produces frames in another format and refuses a closed stream with
// the wrong error.
type wrongTTS struct{}

func (wrongTTS) ID() speech.ProviderID             { return "wrong-tts" }
func (wrongTTS) Capabilities() speech.Capabilities { return speech.Capabilities{} }
func (wrongTTS) OpenTTS(context.Context, speech.TTSConfig) (speech.TTSStream, error) {
	return &wrongTTSStream{audio: make(chan media.Frame, 16)}, nil
}

type wrongTTSStream struct {
	audio  chan media.Frame
	closed bool
	ended  bool
}

func (s *wrongTTSStream) Synthesize(speech.Chunk) error {
	if s.closed {
		return errors.New("some other error") // the defect
	}
	s.audio <- media.Frame{Format: media.PCM16Mono16k(), Payload: make([]byte, 640)} // the defect: not the config's 8 kHz
	return nil
}
func (s *wrongTTSStream) Audio() <-chan media.Frame { return s.audio }
func (s *wrongTTSStream) CloseSend() error {
	if !s.ended {
		s.ended = true
		close(s.audio)
	}
	return nil
}
func (s *wrongTTSStream) Close() error { s.closed = true; return s.CloseSend() }
func (s *wrongTTSStream) Err() error   { return errors.New("a failure after a normal end") } // the defect

func TestTheTTSChecksCatchAWrongVoice(t *testing.T) {
	sub := TTSSubject{New: func(*testing.T) speech.TTSProvider { return &wrongTTS{} }, Config: ttsConfig}
	failing(t, TTSIntegrationChecks(t, sub), "frames are in the configured format")
	failing(t, TTSIntegrationChecks(t, sub), "synthesize after close reports a closed session")
	failing(t, TTSIntegrationChecks(t, sub), "err is nil after a normal end")
}

// stuckTTS holds OpenTTS (when open is set) or else every Synthesize until
// release is closed, whatever the context.
type stuckTTS struct {
	open    bool
	release chan struct{}
}

func (stuckTTS) ID() speech.ProviderID             { return "stuck-tts" }
func (stuckTTS) Capabilities() speech.Capabilities { return speech.Capabilities{} }
func (s stuckTTS) OpenTTS(context.Context, speech.TTSConfig) (speech.TTSStream, error) {
	if s.open {
		<-s.release // the defect
		return nil, errors.New("released")
	}
	return &stuckTTSStream{release: s.release, audio: make(chan media.Frame)}, nil
}

type stuckTTSStream struct {
	release chan struct{}
	audio   chan media.Frame
	once    sync.Once
}

func (s *stuckTTSStream) Synthesize(speech.Chunk) error {
	<-s.release // the defect
	return errors.New("released")
}
func (s *stuckTTSStream) Audio() <-chan media.Frame { return s.audio }
func (s *stuckTTSStream) CloseSend() error          { s.once.Do(func() { close(s.audio) }); return nil }
func (s *stuckTTSStream) Close() error              { return s.CloseSend() }

func TestTheTTSChecksCatchAStuckVoice(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	stuck := func(open bool) TTSSubject {
		return TTSSubject{
			New:    func(*testing.T) speech.TTSProvider { return stuckTTS{open: open, release: release} },
			Config: ttsConfig, Bound: 50 * time.Millisecond,
		}
	}
	failing(t, TTSIntegrationChecks(t, stuck(false)), "synthesize returns promptly")
	failing(t, TTSIntegrationChecks(t, stuck(true)), "a cancelled context does not hold OpenTTS")
}
