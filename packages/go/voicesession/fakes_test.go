package voicesession

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/audiointel"
	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/governance"
	"github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// Deterministic stand-ins. No real provider, model, audio or telephony.
// Every sentence is a TEST PLACEHOLDER: no caller-facing wording is approved.
// ---------------------------------------------------------------------------

var (
	langEN = speech.Language("en-GB")
	format = media.PCM16Mono16k()
)

// ---- the call leg -----------------------------------------------------------

type fakeLeg struct {
	answered chan struct{}
	hungUp   chan struct{}
	frames   chan media.Frame
	out      *sink
	released atomic.Int32
	seq      atomic.Uint64

	answerOnce, hangOnce sync.Once
}

func newFakeLeg() *fakeLeg {
	return &fakeLeg{
		answered: make(chan struct{}), hungUp: make(chan struct{}),
		frames: make(chan media.Frame, 64), out: &sink{},
	}
}

func (l *fakeLeg) Answered() <-chan struct{}  { return l.answered }
func (l *fakeLeg) HungUp() <-chan struct{}    { return l.hungUp }
func (l *fakeLeg) Frames() <-chan media.Frame { return l.frames }
func (l *fakeLeg) Output() voice.FrameSink    { return l.out }
func (l *fakeLeg) Release() error             { l.released.Add(1); return nil }

func (l *fakeLeg) answer() { l.answerOnce.Do(func() { close(l.answered) }) }
func (l *fakeLeg) hangUp() { l.hangOnce.Do(func() { close(l.hungUp) }) }

// feed sends caller audio frames.
func (l *fakeLeg) feed(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		payload := make([]byte, format.BytesFor(20*time.Millisecond))
		select {
		case l.frames <- media.Frame{Sequence: l.seq.Add(1), Format: format, Payload: payload}:
		case <-time.After(5 * time.Second):
			t.Fatal("the leg's frame queue is stuck")
		}
	}
}

// sink is the caller's ear.
type sink struct {
	n     atomic.Int64
	delay time.Duration
}

func (s *sink) Deliver(ctx context.Context, _ media.Frame) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.n.Add(1)
	return nil
}

// ---- audio intelligence: one scripted action per frame ---------------------

type action int

const (
	actNone action = iota
	actOnset
	actEnd
	actBarge
)

type fakeIntel struct {
	mu      sync.Mutex
	queue   []action
	refused atomic.Int32
}

// script queues actions for the next frames.
func (i *fakeIntel) script(acts ...action) {
	i.mu.Lock()
	i.queue = append(i.queue, acts...)
	i.mu.Unlock()
}

func (i *fakeIntel) Analyze(
	ctx context.Context, _ media.Frame, state audiointel.ConversationState,
	controller audiointel.SpeechController, _ audiointel.OutboundEnvelope,
) (audiointel.Analysis, error) {
	i.mu.Lock()
	act := actNone
	if len(i.queue) > 0 {
		act, i.queue = i.queue[0], i.queue[1:]
	}
	i.mu.Unlock()

	var a audiointel.Analysis
	switch act {
	case actOnset:
		a.VAD.OnsetConfirmed = true
	case actEnd:
		a.Endpoint.Confirmed = true
	case actBarge:
		// The caller starts talking over the agent: an onset, and, as the
		// real detector does only while the agent holds the floor, an
		// interruption.
		a.VAD.OnsetConfirmed = true
		if state.AgentSpeaking && controller != nil {
			if err := controller.Interrupt(ctx, audiointel.ReasonCallerSpoke); err != nil {
				i.refused.Add(1)
			}
		}
	}
	return a, nil
}

// ---- recognition: one scripted transcript per stream -----------------------

type heard struct {
	text string
	conf float64
	err  error // reported through the stream's Err, as the whisper adapters do

	// The recognition deadline's cases (VA-9):
	partial string // said as a partial before anything else
	hang    bool   // then nothing more, whatever happens, until the stream is closed
	onEnd   bool   // the final only once the caller's audio is ended (CloseSend)
}

type fakeSTT struct {
	mu      sync.Mutex
	script  []heard
	opened  int
	streams []*sttStream
	openErr error // the recogniser is down: every OpenSTT fails
}

func (f *fakeSTT) ID() speech.ProviderID { return "stt-test" }
func (f *fakeSTT) Capabilities() speech.Capabilities {
	return speech.Capabilities{
		Streaming: true, PartialResults: true,
		Languages: []speech.Language{langEN}, SampleRates: []media.SampleRate{media.Rate16kHz},
	}
}

func (f *fakeSTT) OpenSTT(_ context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	f.mu.Lock()
	h := heard{text: "test placeholder question", conf: 0.9}
	if f.opened < len(f.script) {
		h = f.script[f.opened]
	} else if len(f.script) > 0 {
		h = f.script[len(f.script)-1]
	}
	f.opened++
	f.mu.Unlock()
	s := &sttStream{
		h: h, cfg: cfg, results: make(chan speech.TranscriptSegment, 1),
		heard: make(chan struct{}), endCh: make(chan struct{}),
	}
	f.mu.Lock()
	f.streams = append(f.streams, s)
	f.mu.Unlock()
	go s.emit()
	return s, nil
}

// stream returns the i-th recogniser stream opened (from 0), or nil.
func (f *fakeSTT) stream(i int) *sttStream {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < len(f.streams) {
		return f.streams[i]
	}
	return nil
}

func (f *fakeSTT) openedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened
}

type sttStream struct {
	h        heard
	cfg      speech.STTConfig
	results  chan speech.TranscriptSegment
	heard    chan struct{}
	once     sync.Once
	doneOnce sync.Once
	closed   chan struct{}
	mu       sync.Mutex

	endCh   chan struct{} // closed by the first CloseSend
	endOnce sync.Once
	ended   atomic.Int32 // CloseSend calls
}

func (s *sttStream) emit() {
	defer close(s.results)
	s.mu.Lock()
	if s.closed == nil {
		s.closed = make(chan struct{})
	}
	closed := s.closed
	s.mu.Unlock()
	select {
	case <-s.heard:
	case <-closed:
		return
	}
	if s.h.partial != "" {
		select {
		case s.results <- speech.TranscriptSegment{
			Session: s.cfg.Session, Turn: s.cfg.Turn, Segment: "seg-0", Text: s.h.partial, Confidence: 0.5,
		}:
		case <-closed:
			return
		}
	}
	if s.h.hang {
		<-closed
		return
	}
	if s.h.onEnd {
		select {
		case <-s.endCh:
		case <-closed:
			return
		}
	}
	if s.h.text == "" {
		return
	}
	select {
	case s.results <- speech.TranscriptSegment{
		Session: s.cfg.Session, Turn: s.cfg.Turn, Segment: "seg-1", Sequence: 1,
		Text: s.h.text, Confidence: s.h.conf, IsFinal: true,
	}:
	case <-closed:
	}
}

func (s *sttStream) Write(media.Frame) error {
	s.once.Do(func() { close(s.heard) })
	return nil
}
func (s *sttStream) Results() <-chan speech.TranscriptSegment { return s.results }
func (s *sttStream) CloseSend() error {
	s.ended.Add(1)
	s.endOnce.Do(func() { close(s.endCh) })
	return nil
}

func (s *sttStream) Close() error {
	s.mu.Lock()
	if s.closed == nil {
		s.closed = make(chan struct{})
	}
	c := s.closed
	s.mu.Unlock()
	s.doneOnce.Do(func() { close(c) })
	return nil
}
func (s *sttStream) Err() error { return s.h.err }

// ---- synthesis: frames per clause, with scripted faults --------------------

type fakeTTS struct {
	frames int
	gap    time.Duration

	mu     sync.Mutex
	faults map[int]string // by stream index, from 0: "crash" | "hang" | "refuse"
	opened int
	said   []string // every clause accepted, in order
}

// spoken returns every clause the voice accepted, in order.
func (f *fakeTTS) spoken() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.said...)
}

func (f *fakeTTS) record(text string) {
	f.mu.Lock()
	f.said = append(f.said, text)
	f.mu.Unlock()
}

func (f *fakeTTS) openedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened
}

func (f *fakeTTS) ID() speech.ProviderID { return "tts-test" }
func (f *fakeTTS) Capabilities() speech.Capabilities {
	return speech.Capabilities{
		Streaming: true, Languages: []speech.Language{langEN}, SampleRates: []media.SampleRate{media.Rate16kHz},
	}
}

func (f *fakeTTS) OpenTTS(_ context.Context, cfg speech.TTSConfig) (speech.TTSStream, error) {
	f.mu.Lock()
	fault := f.faults[f.opened]
	f.opened++
	f.mu.Unlock()
	frames := f.frames
	if frames == 0 {
		frames = 2
	}
	s := &ttsStream{
		fault: fault, frames: frames, gap: f.gap, format: cfg.Format, record: f.record,
		chunks: make(chan speech.Chunk, 64), audio: make(chan media.Frame, 64), done: make(chan struct{}),
	}
	go s.produce()
	return s, nil
}

type ttsStream struct {
	record func(string)
	fault  string
	frames int
	gap    time.Duration
	format media.AudioFormat
	chunks chan speech.Chunk
	audio  chan media.Frame
	done   chan struct{}
	seq    uint64

	mu        sync.Mutex
	sendDone  bool
	closeOnce sync.Once
}

func (s *ttsStream) produce() {
	defer close(s.audio)
	if s.fault == "hang" {
		<-s.done
		return
	}
	for range s.chunks {
		if s.fault == "crash" {
			continue
		}
		for i := 0; i < s.frames; i++ {
			if s.gap > 0 {
				select {
				case <-time.After(s.gap):
				case <-s.done:
					return
				}
			}
			s.seq++
			f := media.Frame{Sequence: s.seq, Format: s.format, Payload: make([]byte, s.format.BytesFor(20*time.Millisecond))}
			select {
			case s.audio <- f:
			case <-s.done:
				return
			}
		}
	}
}

func (s *ttsStream) Synthesize(c speech.Chunk) error {
	if s.fault == "refuse" {
		return fmt.Errorf("%w: test voice refuses", speech.ErrInvalidAudio)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sendDone {
		return speech.ErrSpeechSessionClosed
	}
	select {
	case s.chunks <- c:
		s.record(c.Text)
		return nil
	case <-s.done:
		return speech.ErrSpeechSessionClosed
	}
}

func (s *ttsStream) Audio() <-chan media.Frame { return s.audio }

func (s *ttsStream) CloseSend() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sendDone {
		s.sendDone = true
		close(s.chunks)
	}
	return nil
}

func (s *ttsStream) Close() error {
	s.closeOnce.Do(func() { close(s.done) })
	_ = s.CloseSend()
	return nil
}

func (s *ttsStream) Err() error {
	if s.fault == "crash" {
		return errors.New("test voice exited")
	}
	return nil
}

// ---- generation: the real runtime dispatcher over scripted tokens ---------

type fakeGenerator struct {
	tokens []string
	gap    time.Duration
	faults map[int]string // by call, from 0: "unavailable" (fails to start) | "midstream" | "stall"
	calls  int

	// clock, when set, keeps the dispatcher's DEFAULT stall check
	// (MaxChunkGap, 2 s) on this fake clock, so a test advances it exactly.
	// Unset, the check is off and a stall ends only by the turn timeout.
	clock *rt.FakeClock

	mu      sync.Mutex
	specs   []rt.GenerateSpec
	streams []*tokenStream
}

// stream returns the token stream of generation i (from 0), or nil.
func (g *fakeGenerator) stream(i int) *tokenStream {
	g.mu.Lock()
	defer g.mu.Unlock()
	if i < len(g.streams) {
		return g.streams[i]
	}
	return nil
}

func (g *fakeGenerator) Generate(ctx context.Context, spec rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error) {
	g.mu.Lock()
	g.specs = append(g.specs, spec)
	fault := g.faults[g.calls]
	g.calls++
	g.mu.Unlock()
	if fault == "unavailable" {
		return nil, fmt.Errorf("%w: test model unavailable", rt.ErrProviderUnavailable)
	}
	dcfg := rt.DefaultDispatcherConfig()
	dcfg.SinkWriteTimeout = 5 * time.Second
	var clock rt.Clock
	if g.clock != nil {
		clock = g.clock
	} else {
		dcfg.MaxChunkGap = 0
	}
	d, err := rt.NewDispatcher(dcfg, clock, nil)
	if err != nil {
		return nil, err
	}
	for _, s := range sinks {
		if err := d.AddSink(s); err != nil {
			return nil, err
		}
	}
	tokens := g.tokens
	if len(tokens) == 0 {
		tokens = []string{"Test placeholder answer."}
	}
	stream := &tokenStream{tokens: tokens, gap: g.gap}
	switch fault {
	case "midstream":
		stream.failAfter = 1
	case "stall":
		// The model sends one token, then nothing, until it is stopped.
		stream.stallAfter, stream.stop = 1, make(chan struct{})
	}
	g.mu.Lock()
	g.streams = append(g.streams, stream)
	g.mu.Unlock()
	go func() { d.Run(ctx, stream) }()
	return d, nil
}

func (g *fakeGenerator) asked() []rt.GenerateSpec {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]rt.GenerateSpec(nil), g.specs...)
}

type tokenStream struct {
	tokens    []string
	gap       time.Duration
	pos       int
	failAfter int // >0: the model dies after this many tokens

	// stop, when set, makes the model go silent after stallAfter tokens
	// until Close.
	stallAfter int
	stop       chan struct{}
	stopOnce   sync.Once
}

func (s *tokenStream) Recv() (rt.Chunk, error) {
	if s.failAfter > 0 && s.pos >= s.failAfter {
		return rt.Chunk{}, errors.New("test model died mid-answer")
	}
	if s.stop != nil && s.pos >= s.stallAfter {
		<-s.stop
		return rt.Chunk{}, errors.New("test model stream closed")
	}
	if s.pos >= len(s.tokens) {
		return rt.Chunk{Kind: rt.ChunkDone, Index: s.pos}, nil
	}
	if s.gap > 0 {
		time.Sleep(s.gap)
	}
	c := rt.Chunk{Kind: rt.ChunkText, Text: s.tokens[s.pos], Index: s.pos}
	s.pos++
	return c, nil
}

// stopped reports whether the stream was closed: a stalled model released.
func (s *tokenStream) stopped() bool {
	if s.stop == nil {
		return false
	}
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

func (s *tokenStream) Close() error {
	if s.stop != nil {
		s.stopOnce.Do(func() { close(s.stop) })
	}
	return nil
}

// ---- governance, engine, prompts --------------------------------------------

type allowAll struct{}

func (allowAll) Decide(governance.Request) governance.Decision {
	return governance.Decision{Outcome: governance.OutcomeAllow, Reason: "test"}
}

type fixedClassifier struct{}

func (fixedClassifier) Classify(conversation.Utterance, conversation.Expectation) ([]conversation.Candidate, []conversation.Slot, error) {
	return []conversation.Candidate{{Name: "check_balance", Confidence: 0.95}}, nil, nil
}

// testPrompts is placeholder wording, by kind. Not approved wording, and not
// a proposal for it.
type testPrompts map[PromptKind]bool

func (p testPrompts) Prompt(kind PromptKind, attempt int) (Prompt, bool) {
	if !p[kind] {
		return Prompt{}, false
	}
	return Prompt{ID: fmt.Sprintf("test-%s-%d", kind, attempt), Text: "Test placeholder sentence."}, true
}

func allPrompts() testPrompts {
	return testPrompts{
		PromptAnnouncement: true, PromptOpening: true, PromptSilence: true, PromptSilenceEnd: true,
		PromptClarifyNoise: true, PromptApology: true, PromptGoodbye: true, PromptFaultEnd: true,
	}
}

// ---- the call under test ----------------------------------------------------

type callOpts struct {
	prompts     PromptLibrary
	stt         []heard
	ttsFrames   int
	ttsGap      time.Duration
	ttsFaults   map[int]string
	tokens      []string
	tokenGap    time.Duration
	genClock    *rt.FakeClock  // the model's stall check on a fake clock, at its default gap
	clock       *rt.FakeClock  // the pipeline's and the session's clock: the deadline and silence
	utterance   time.Duration  // MaxUtteranceDuration; zero is the session's default (30 s)
	callID      voice.CallID   // zero is "call-test"
	ceiling     *voice.Config  // the service's text ceiling (D6)
	metrics     *Metrics       // the session's measurements
	genFaults   map[int]string // by generation call, from 0
	system      string         // the pipeline's system instruction
	turnTimeout time.Duration
	silence     SilencePolicy
	faultBudget int
	window      WindowLimits
	sttDown     error
	carrier     bool // run the call over the fake carrier rather than the simple leg
	noTTS       bool // register no voice at all
}

type call struct {
	s       *Session
	leg     *fakeLeg
	carrier *fakeCarrier
	intel   *fakeIntel
	stt     *fakeSTT
	tts     *fakeTTS
	gen     *fakeGenerator
	conv    *conversation.Conversation

	sum    Summary
	runErr error
	ran    chan struct{}
}

func newCall(t *testing.T, o callOpts) *call {
	t.Helper()
	cfg, c := newCallConfig(t, o)
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.s = s
	return c
}

// newCallConfig builds one call's configuration and stand-ins, without the
// session: for a test that builds or runs sessions itself (a Manager).
func newCallConfig(t *testing.T, o callOpts) (Config, *call) {
	t.Helper()
	if o.callID == "" {
		o.callID = "call-test"
	}
	if o.turnTimeout == 0 {
		o.turnTimeout = 10 * time.Second
	}
	if o.silence.Window == 0 {
		o.silence = SilencePolicy{Window: time.Hour} // out of the way unless a test wants it
	}
	router, err := speech.NewProviderRouter(speech.DefaultRouterConfig(), nil, nil)
	if err != nil {
		t.Fatalf("router: %v", err)
	}
	reg, err := voice.NewProviderRegistry(voice.ModeDevelopment, router)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	stt := &fakeSTT{script: o.stt, openErr: o.sttDown}
	tts := &fakeTTS{frames: o.ttsFrames, gap: o.ttsGap, faults: o.ttsFaults}
	spec := voice.ProviderSpec{
		Class: voice.ClassProduction, Tier: speech.TierPrimary, Engine: "whisper.cpp", Version: "1.7.4",
		Model:    voice.ModelIdentity{Model: voice.ModelID("ggml-base-en"), Quantization: "q5_1"},
		Locality: voice.LocalityProcess,
	}
	if regErr := reg.RegisterSTT(stt, spec); regErr != nil {
		t.Fatalf("RegisterSTT: %v", regErr)
	}
	spec.Engine, spec.Model = "piper", voice.ModelIdentity{Model: voice.ModelID("test-voice")}
	if !o.noTTS {
		if regErr := reg.RegisterTTS(tts, spec); regErr != nil {
			t.Fatalf("RegisterTTS: %v", regErr)
		}
	}

	eng, err := conversation.NewEngine(conversation.DefaultConfig(), conversation.WithClassifier(fixedClassifier{}))
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	conv, err := eng.Begin(conversation.ConversationID(fmt.Sprintf("conv-%p", t)), "")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	leg, intel := newFakeLeg(), &fakeIntel{}
	var callLeg CallLeg = leg
	var carrier *fakeCarrier
	if o.carrier {
		carrier = newFakeCarrier()
		callLeg = carrier
	}
	gen := &fakeGenerator{tokens: o.tokens, gap: o.tokenGap, faults: o.genFaults, clock: o.genClock}
	cfg := Config{
		Leg: callLeg, Conversation: conv, Prompts: o.prompts, Silence: o.silence,
		FaultBudget: o.faultBudget, Window: o.window, TextCeiling: o.ceiling, Metrics: o.metrics,
		Pipeline: voice.PipelineConfig{
			Session: voice.SessionID("ses-test"), Call: o.callID,
			Language: langEN, Format: format, Registry: reg, Intel: intel,
			Governor: allowAll{}, Generator: gen, Metrics: voice.NewVoiceMetrics(),
			MaxPendingFrames: 64, MaxPendingSegments: 16, MaxPendingAudio: 64,
			TurnTimeout: o.turnTimeout, Tier: rt.TierFast,
			Actor: governance.ActorID("voice-agent"), MaxOutputTokens: 256, System: o.system,
			Clock: pipelineClock(o.clock), MaxUtteranceDuration: o.utterance,
		},
	}
	return cfg, &call{
		leg: leg, carrier: carrier, intel: intel, stt: stt, tts: tts, gen: gen, conv: conv,
		ran: make(chan struct{}),
	}
}

// pipelineClock is the test's fake clock as an rt.Clock, or nil for the
// system clock (a nil *FakeClock must not become a non-nil interface).
func pipelineClock(c *rt.FakeClock) rt.Clock {
	if c == nil {
		return nil
	}
	return c
}

// run starts the actor; the call ends at the test's end if nothing ended it.
func (c *call) run(ctx context.Context, t *testing.T) {
	t.Helper()
	go func() {
		c.sum, c.runErr = c.s.Run(ctx)
		close(c.ran)
	}()
	t.Cleanup(func() {
		c.leg.hangUp()
		if c.carrier != nil {
			c.carrier.hangUp()
		}
		select {
		case <-c.ran:
		case <-time.After(30 * time.Second):
			t.Error("the session did not end")
		}
	})
}

// ended waits for Run to return and gives its summary.
func (c *call) ended(t *testing.T) Summary {
	t.Helper()
	select {
	case <-c.ran:
	case <-time.After(30 * time.Second):
		t.Fatal("the session did not end")
	}
	if c.runErr != nil {
		t.Fatalf("Run: %v", c.runErr)
	}
	return c.sum
}

// waitFor polls a condition about the call.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// listening waits for the pipeline to give the caller the floor.
func (c *call) listening(t *testing.T) {
	t.Helper()
	waitFor(t, "the floor to be the caller's", func() bool { return c.s.fsm.State() == voice.StateListening })
}

// says plays one caller utterance: an onset frame, then an endpoint frame.
func (c *call) says(t *testing.T) {
	t.Helper()
	c.intel.script(actOnset, actEnd)
	c.leg.feed(t, 2)
}

// engineStates lists the states the engine passed through.
func (c *call) engineStates() []conversation.State {
	var out []conversation.State
	for _, r := range c.conv.Trace() {
		out = append(out, r.To)
	}
	return out
}

func hasState(states []conversation.State, want conversation.State) bool {
	for _, s := range states {
		if s == want {
			return true
		}
	}
	return false
}
