package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// G10: every way a turn ends can be told apart
// ---------------------------------------------------------------------------
//
// "completed" with reason "ok" covered an answered turn and a turn the engine
// chose not to answer; a recogniser that reported its own failure looked like a
// caller who said nothing; a synthesiser that refused or crashed looked like an
// answer. The TurnReport says what the turn did, and OnTurnComplete's outcome
// and reason no longer hide a provider fault.

// reportObserver records both the outcome callback and the full report.
type reportObserver struct {
	*recordingObserver

	mu      sync.Mutex
	reports []TurnReport
	arrived chan struct{}
}

func newReportObserver() *reportObserver {
	return &reportObserver{recordingObserver: newObserver(), arrived: make(chan struct{}, 64)}
}

func (o *reportObserver) OnTurnReport(r TurnReport) {
	o.mu.Lock()
	o.reports = append(o.reports, r)
	o.mu.Unlock()
	select {
	case o.arrived <- struct{}{}:
	default:
	}
}

func (o *reportObserver) all() []TurnReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]TurnReport(nil), o.reports...)
}

// first waits for the first report.
func (o *reportObserver) first(t *testing.T, d time.Duration) TurnReport {
	t.Helper()
	select {
	case <-o.arrived:
	case <-time.After(d):
		t.Fatalf("no turn report within %s; observed: %v", d, o.order())
	}
	return o.all()[0]
}

// newHarnessWith is newHarness with other providers registered (nil keeps the
// harness's own), another media sink (nil keeps it), and a reporting observer.
func newHarnessWith(
	t *testing.T, o harnessOpts, stt speech.STTProvider, tts speech.TTSProvider, out FrameSink,
) (*harness, *reportObserver) {
	t.Helper()
	h := newHarness(t, o)
	if stt == nil {
		stt = h.stt
	}
	if tts == nil {
		tts = h.tts
	}
	cfg := h.pipeline.cfg
	reg := newRegistry(t, ModeDevelopment)
	if err := reg.RegisterSTT(stt, sttSpec()); err != nil {
		t.Fatalf("RegisterSTT: %v", err)
	}
	spec := sttSpec()
	spec.Engine = "piper"
	spec.Model = ModelIdentity{Model: ModelID("test-voice")}
	if err := reg.RegisterTTS(tts, spec); err != nil {
		t.Fatalf("RegisterTTS: %v", err)
	}
	cfg.Registry = reg
	if out != nil {
		cfg.Output = out
	}
	obs := newReportObserver()
	cfg.Observer = obs
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline, h.obs = p, obs.recordingObserver
	return h, obs
}

// runReported starts the pipeline, feeds one turn, and returns its report.
func runReported(t *testing.T, h *harness, obs *reportObserver) TurnReport {
	t.Helper()
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = h.pipeline.Disconnect() })
	h.feed(t, 4)
	return obs.first(t, 20*time.Second)
}

// wantReport compares the facts a test cares about.
type wantReport struct {
	outcome     TurnOutcome
	reason      string
	stage       PipelineStage
	transcribed bool
	planned     bool
	action      conversation.Action
	spoke       bool
}

func checkReport(t *testing.T, h *harness, obs *reportObserver, r TurnReport, w wantReport) {
	t.Helper()
	if r.Outcome != w.outcome || r.Reason != w.reason {
		t.Errorf("reported %s (%s), want %s (%s)", r.Outcome, r.Reason, w.outcome, w.reason)
	}
	if r.Stage != w.stage {
		t.Errorf("ended at stage %s, want %s", r.Stage, w.stage)
	}
	if r.Transcribed != w.transcribed || r.Planned != w.planned {
		t.Errorf("transcribed=%t planned=%t, want %t, %t", r.Transcribed, r.Planned, w.transcribed, w.planned)
	}
	if w.planned && r.Action != w.action {
		t.Errorf("the plan was %v, want %v", r.Action, w.action)
	}
	if spoke := r.FramesSpoken > 0; spoke != w.spoke {
		t.Errorf("%d frames spoken; want spoken=%t", r.FramesSpoken, w.spoke)
	}
	if r.Turn == "" {
		t.Error("the report names no turn")
	}
	// The outcome callback agrees with the report for every turn it sees.
	if r.Outcome != OutcomeCancelled {
		h.obs.mu.Lock()
		outcome, reason := h.obs.outcome, h.obs.reason
		h.obs.mu.Unlock()
		if outcome != r.Outcome || reason != r.Reason {
			t.Errorf("OnTurnComplete said %s (%s); the report says %s (%s)", outcome, reason, r.Outcome, r.Reason)
		}
	}
}

// exactlyOne checks, after the call has ended, that one turn produced one
// report.
func exactlyOne(t *testing.T, h *harness, obs *reportObserver) {
	t.Helper()
	_ = h.pipeline.Disconnect()
	<-h.pipeline.Done()
	if n := len(obs.all()); n != 1 {
		t.Errorf("%d reports for one turn, want 1: %+v", n, obs.all())
	}
}

// ---- the turn was answered or deliberately not --------------------------

func TestTurnReport_AnAnsweredTurn(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeCompleted, reason: ReasonOK, stage: StageAudioOut,
		transcribed: true, planned: true, action: conversation.ActionRespond, spoke: true,
	})
	if got := uint64(h.out.count()); r.FramesSpoken != got {
		t.Errorf("the report says %d frames spoken; the media sink received %d", r.FramesSpoken, got)
	}
	exactlyOne(t, h, obs)
}

func TestTurnReport_TheEngineChoseNotToAnswer(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{action: conversation.ActionClarify}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeCompleted, reason: ReasonNoResponse, stage: StagePlan,
		transcribed: true, planned: true, action: conversation.ActionClarify,
	})
	if h.gen.started.Load() != 0 {
		t.Error("a turn the engine chose not to answer reached the model")
	}
	exactlyOne(t, h, obs)
}

// ---- recognition ----------------------------------------------------------

func TestTurnReport_AnEmptyTranscript(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{sttFault: "invalid"}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{outcome: OutcomeCompleted, reason: ReasonEmptyTranscript, stage: StageRecognise})
	if h.planner.calls.Load() != 0 {
		t.Error("an empty transcript reached the engine")
	}
	exactlyOne(t, h, obs)
}

// erringSTT is a recogniser whose streams report a failure through the optional
// Err method the real whisper adapters implement.
type erringSTT struct {
	*recordingSTT
	err error
}

func (e erringSTT) OpenSTT(ctx context.Context, cfg speech.STTConfig) (speech.STTStream, error) {
	s, err := e.recordingSTT.OpenSTT(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return erringSTTStream{STTStream: s, err: e.err}, nil
}

type erringSTTStream struct {
	speech.STTStream
	err error
}

func (s erringSTTStream) Err() error { return s.err }

func TestTurnReport_ARecogniserThatReportsItsFailure(t *testing.T) {
	t.Parallel()
	crashed := erringSTT{
		recordingSTT: &recordingSTT{id: speech.ProviderID("stt-test"), fault: "crash", afterAudio: true},
		err:          errors.New("whisper exited with status 3"),
	}
	h, obs := newHarnessWith(t, harnessOpts{}, crashed, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{outcome: OutcomeFailed, reason: ReasonCrashed, stage: StageRecognise})
	if h.planner.calls.Load() != 0 {
		t.Error("a failed recognition reached the engine")
	}
	if err := h.pipeline.Err(); !errors.Is(err, ErrProviderFailed) {
		t.Errorf("the recogniser's failure was recorded as %v, want ErrProviderFailed", err)
	}
	if got := h.metrics.TurnsCompleted.Value(string(OutcomeFailed)); got != 1 {
		t.Errorf("%d turns counted failed, want 1", got)
	}
	// One provider fault costs the turn, not the call.
	waitState(t, h, StateListening)
	exactlyOne(t, h, obs)
}

// A recogniser that reports a failure AFTER producing a usable transcript: the
// caller's words are answered. Only an empty result is ambiguous between
// silence and a fault, which is what the adapters' Err exists to settle.
func TestTurnReport_AUsableTranscriptIsAnsweredDespiteALateRecogniserError(t *testing.T) {
	t.Parallel()
	late := erringSTT{
		recordingSTT: &recordingSTT{id: speech.ProviderID("stt-test"), segments: defaultSegments(), afterAudio: true},
		err:          errors.New("whisper exited with status 3"),
	}
	h, obs := newHarnessWith(t, harnessOpts{}, late, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeCompleted, reason: ReasonOK, stage: StageAudioOut,
		transcribed: true, planned: true, action: conversation.ActionRespond, spoke: true,
	})
	exactlyOne(t, h, obs)
}

func TestTurnReport_TheEngineFailed(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{plannerErr: errors.New("engine refused")}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonInvalidOutput, stage: StagePlan, transcribed: true,
	})
	exactlyOne(t, h, obs)
}

func TestTurnReport_GovernanceDenied(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{deny: true}, nil, nil, nil)
	r := runReported(t, h, obs)
	if r.Outcome != OutcomeDenied || r.Stage != StagePlan || !r.Planned || !r.Transcribed || r.FramesSpoken != 0 {
		t.Errorf("a denied turn was reported %+v", r)
	}
	exactlyOne(t, h, obs)
}

// ---- generation and synthesis ---------------------------------------------

func TestTurnReport_TheModelFailed(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{
		generatorErr: fmt.Errorf("%w: no model is available", rt.ErrProviderUnavailable),
	}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonUnavailable, stage: StageGenerate,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

// erringTTS is a voice whose streams report a failure through the optional Err
// method the real piper adapter implements.
type erringTTS struct {
	*recordingTTS
	err error
}

func (e erringTTS) OpenTTS(ctx context.Context, cfg speech.TTSConfig) (speech.TTSStream, error) {
	s, err := e.recordingTTS.OpenTTS(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return erringTTSStream{TTSStream: s, err: e.err}, nil
}

type erringTTSStream struct {
	speech.TTSStream
	err error
}

func (s erringTTSStream) Err() error { return s.err }

func TestTurnReport_ASynthesiserThatReportsItsFailure(t *testing.T) {
	t.Parallel()
	crashed := erringTTS{
		recordingTTS: &recordingTTS{id: speech.ProviderID("tts-test"), framesPerChunk: 1, audioFault: "crash"},
		err:          errors.New("piper exited with status 1"),
	}
	h, obs := newHarnessWith(t, harnessOpts{}, nil, crashed, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonCrashed, stage: StageSynthesise,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	waitState(t, h, StateListening)
	exactlyOne(t, h, obs)
}

func TestTurnReport_ASynthesiserThatRefusesEveryChunk(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{
		ttsSynthErr: fmt.Errorf("%w: unsupported voice", speech.ErrInvalidAudio),
	}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonInvalidOutput, stage: StageSynthesise,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

// A voice that takes the answer and returns no audio, without reporting any
// failure: nobody heard an answer, so the turn did not complete one.
func TestTurnReport_AVoiceThatReturnsNoAudio(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{ttsFault: "crash"}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonInvalidOutput, stage: StageSynthesise,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	if len(h.tts.submissions()) == 0 {
		t.Error("no text reached the voice; the silent voice was not exercised")
	}
	exactlyOne(t, h, obs)
}

// A model that returns no text at all.
func TestTurnReport_AModelThatSaysNothing(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{tokens: []string{""}}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonInvalidOutput, stage: StageGenerate,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

// behindSink is media that is always too far behind to take a frame.
type behindSink struct{}

func (behindSink) Deliver(context.Context, media.Frame) error { return ErrBackpressure }

// Media that never takes a frame is the media's problem: the turn failed at the
// output, with queue_full, and no provider is blamed.
func TestTurnReport_MediaTooFarBehindToTakeAnyAudio(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{}, nil, nil, behindSink{})
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonQueueFull, stage: StageAudioOut,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	if err := h.pipeline.Err(); err != nil {
		t.Errorf("a slow media leg was recorded as a provider fault: %v", err)
	}
	exactlyOne(t, h, obs)
}

// brokenGenerator streams some tokens, then fails, through the real runtime
// dispatcher.
type brokenGenerator struct {
	tokens []string
	err    error
}

func (g brokenGenerator) Generate(ctx context.Context, _ rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error) {
	dcfg := rt.DefaultDispatcherConfig()
	dcfg.SinkWriteTimeout = 5 * time.Second
	dcfg.MaxChunkGap = 0
	d, err := rt.NewDispatcher(dcfg, nil, nil)
	if err != nil {
		return nil, err
	}
	for _, s := range sinks {
		if err := d.AddSink(s); err != nil {
			return nil, err
		}
	}
	go func() { d.Run(ctx, &brokenStream{tokens: g.tokens, err: g.err}) }()
	return d, nil
}

type brokenStream struct {
	tokens []string
	err    error
	pos    int
}

func (s *brokenStream) Recv() (rt.Chunk, error) {
	if s.pos >= len(s.tokens) {
		return rt.Chunk{}, s.err
	}
	c := rt.Chunk{Kind: rt.ChunkText, Text: s.tokens[s.pos], Index: s.pos}
	s.pos++
	return c, nil
}

func (s *brokenStream) Close() error { return nil }

// withGenerator rebuilds the harness's pipeline around another generator.
func withGenerator(t *testing.T, h *harness, g Generator) {
	t.Helper()
	cfg := h.pipeline.cfg
	cfg.Generator = g
	p, err := NewPipeline(cfg)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	h.pipeline = p
}

// A model that dies after part of the answer was spoken failed the turn: the
// caller heard half an answer.
func TestTurnReport_AModelThatFailsMidAnswer(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{}, nil, nil, nil)
	withGenerator(t, h, brokenGenerator{
		tokens: []string{"Your balance is fifty pounds.", " And your"},
		err:    errors.New("the model process exited"),
	})
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonCrashed, stage: StageGenerate,
		transcribed: true, planned: true, action: conversation.ActionRespond, spoke: true,
	})
	if err := h.pipeline.Err(); !errors.Is(err, ErrProviderFailed) {
		t.Errorf("the model's failure was recorded as %v, want ErrProviderFailed", err)
	}
	exactlyOne(t, h, obs)
}

// One that becomes unavailable before saying anything.
func TestTurnReport_AModelThatBecomesUnavailableBeforeAnyText(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{}, nil, nil, nil)
	withGenerator(t, h, brokenGenerator{err: fmt.Errorf("%w: the daemon went away", rt.ErrProviderUnavailable)})
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonUnavailable, stage: StageGenerate,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

// deadSink is media that refuses every frame.
type deadSink struct{}

func (deadSink) Deliver(context.Context, media.Frame) error {
	return errors.New("the media leg is gone")
}

func TestTurnReport_TheAudioCouldNotBeDelivered(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{}, nil, nil, deadSink{})
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeFailed, reason: ReasonCrashed, stage: StageAudioOut,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

func TestTurnReport_ATimedOutTurn(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{ttsFault: "hang", turnTimeout: 400 * time.Millisecond}, nil, nil, nil)
	r := runReported(t, h, obs)
	checkReport(t, h, obs, r, wantReport{
		outcome: OutcomeTimeout, reason: ReasonTurnTimeout, stage: StageSynthesise,
		transcribed: true, planned: true, action: conversation.ActionRespond,
	})
	exactlyOne(t, h, obs)
}

// ---- the session ended under the turn -------------------------------------

// A turn the call's end cut short is reported, to the report observer only, as
// cancelled with the session's reason. OnTurnComplete and the completed-turns
// metric still see nothing: the turn did not complete
// (TestPipeline_HangingUpMidUtteranceCompletesNoTurn).
func TestTurnReport_CancelledWhileGenerating(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{tokenGap: 2 * time.Second}, nil, nil, nil)
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.feed(t, 4)
	deadline := time.Now().Add(10 * time.Second)
	for h.gen.started.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("generation never started")
		}
		time.Sleep(time.Millisecond)
	}
	if err := h.pipeline.Cancel(ReasonCancelled); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	<-h.pipeline.Done()

	reports := obs.all()
	if len(reports) != 1 {
		t.Fatalf("%d reports, want 1: %+v", len(reports), reports)
	}
	r := reports[0]
	if r.Outcome != OutcomeCancelled || r.Reason != ReasonCancelled || r.Stage != StageGenerate || !r.Planned {
		t.Errorf("a turn cancelled while generating was reported %+v", r)
	}
	assertNoCompletion(t, h)
}

func TestTurnReport_HungUpWhileRecognising(t *testing.T) {
	t.Parallel()
	h, obs := newHarnessWith(t, harnessOpts{sttFault: "hang"}, nil, nil, nil)
	if err := h.pipeline.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.feed(t, 4)
	waitState(t, h, StateTranscribing)
	if err := h.pipeline.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	<-h.pipeline.Done()

	reports := obs.all()
	if len(reports) != 1 {
		t.Fatalf("%d reports, want 1: %+v", len(reports), reports)
	}
	r := reports[0]
	if r.Outcome != OutcomeCancelled || r.Reason != ReasonCallEnded || r.Stage != StageRecognise || r.Transcribed {
		t.Errorf("a turn hung up on while recognising was reported %+v", r)
	}
	assertNoCompletion(t, h)
}

func assertNoCompletion(t *testing.T, h *harness) {
	t.Helper()
	if got := h.metrics.TurnsCompleted.Total(); got != 0 {
		t.Errorf("%d turns counted completed for a turn the call's end cut short", got)
	}
	for _, e := range h.obs.order() {
		if e == "turn_complete" {
			t.Error("OnTurnComplete was called for a turn the call's end cut short")
		}
	}
}

func waitState(t *testing.T, h *harness, want SessionState) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for h.fsm.State() != want {
		if time.Now().After(deadline) {
			t.Fatalf("the session is in %s, want %s", h.fsm.State(), want)
		}
		time.Sleep(time.Millisecond)
	}
}
