package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	audiointel "github.com/callscreen/callscreen-platform/packages/go/audiointel"
	conversation "github.com/callscreen/callscreen-platform/packages/go/conversation"
	governance "github.com/callscreen/callscreen-platform/packages/go/governance"
	media "github.com/callscreen/callscreen-platform/packages/go/media"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// The streaming voice pipeline
// ---------------------------------------------------------------------------
//
// # What this file does, and the much longer list of what it does not
//
// It moves one caller's audio through the layers below it and moves the answer
// back. It performs no voice activity detection, no endpointing, no provider
// selection, no dialogue policy, no authorisation and no generation. Every one
// of those belongs to a frozen module, and the value of an orchestration layer
// is precisely that it orchestrates rather than reimplements:
//
//   - Voice activity, overlap and endpointing: audiointel.Session.Analyze.
//   - Provider selection and health: speech.ProviderRouter, reached through
//     [ProviderRegistry], which delegates to it.
//   - Dialogue decisions: conversation.Conversation.Handle, which returns a
//     Plan and never text.
//   - Authorisation: governance.Engine.Decide, on the path to speech, with no
//     branch around it.
//   - Generation: runtime.Kernel.Generate, whose Dispatcher already implements
//     the abort semantics ADR-0011 §5.1 requires.
//   - Sentence boundaries: speech.Chunker.
//
// # Streaming is structural here, not a claim
//
// The generation stage does not collect a response and then cut it up. It
// attaches a [runtime.Sink] to the dispatcher, and the dispatcher delivers each
// chunk as it arrives. That sink pushes text into the chunker and submits every
// completed clause to the synthesiser THE MOMENT the clause completes — while
// the model is still generating the rest of the sentence.
//
// The difference is audible. Buffering a whole response before speaking costs
// the caller the entire generation latency as dead air, which ADR-0007
// describes as "well over a second of dead air before the caller hears
// anything". TestPipeline_SynthesisBeginsBeforeGenerationEnds asserts the
// ordering directly, so the property cannot quietly regress into
// buffer-then-split.
//
// # Every queue is bounded, and a full queue says so
//
// An unbounded queue in front of a slow consumer does not prevent the failure;
// it converts a fast, visible one into a slow, invisible one that ends as an
// out-of-memory kill in the middle of a call. Each stage below has a fixed
// bound and reports [ErrBackpressure] rather than growing.

// ---------------------------------------------------------------------------
// Ports
// ---------------------------------------------------------------------------
//
// Narrow interfaces, each satisfied by the frozen type without an adapter on
// its side. The compile-time assertions below are the point: if a frozen
// signature changes, THIS PACKAGE STOPS COMPILING rather than the mismatch
// surfacing as a pipeline that silently stopped calling governance.
//
// They are not here for mocking. They are here because depending on the
// concrete types would drag their whole assemblies — a kernel with a scheduler
// and a model registry, an engine with a policy store — into the construction
// of a pipeline, and a failure anywhere in that assembly would present as a
// pipeline failure.

// Intelligence is the slice of Phase 11D this pipeline needs.
type Intelligence interface {
	Analyze(
		ctx context.Context,
		f media.Frame,
		state audiointel.ConversationState,
		controller audiointel.SpeechController,
		envelope audiointel.OutboundEnvelope,
	) (audiointel.Analysis, error)
}

// Planner is the slice of Phase 10B this pipeline needs.
//
// It returns a Plan and never text: conversation is a planner, not a generator,
// and the pipeline asking it for words would be asking it to be something it is
// not.
type Planner interface {
	Handle(e conversation.Event) (conversation.Plan, error)
}

// Governor is the slice of Phase 10E this pipeline needs.
type Governor interface {
	Decide(r governance.Request) governance.Decision
}

// Generator is the slice of Phase 10A this pipeline needs.
//
// A Generate that returns an error must not have written to or closed the
// sinks it was given: the pipeline may retry a generation that failed to start
// with the same sink (GenerateRetries). The runtime's kernel behaves so.
type Generator interface {
	Generate(ctx context.Context, spec rt.GenerateSpec, sinks ...rt.Sink) (*rt.Dispatcher, error)
}

// FrameSink is where synthesised audio goes.
//
// The media layer's inbound seam, named as a port because Phase 11B owns
// delivery and this package must not acquire a second opinion about it.
type FrameSink interface {
	// Deliver hands over one frame. It must not block indefinitely; a sink that
	// blocked would stall synthesis and, behind it, generation.
	Deliver(ctx context.Context, f media.Frame) error
}

// Compile-time proof that the frozen types satisfy these ports unadapted.
var (
	_ Intelligence = (*audiointel.Session)(nil)
	_ Planner      = (*conversation.Conversation)(nil)
	_ Governor     = (*governance.Engine)(nil)
	_ Generator    = (*rt.Kernel)(nil)
)

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

// PipelineConfig configures one session's pipeline.
type PipelineConfig struct {
	// Session and Call identify the work.
	Session SessionID
	Call    CallID

	// Language selects providers through the registry.
	Language speech.Language

	// Format is the audio format on both directions of the call.
	Format media.AudioFormat

	// Registry selects providers. Required, and the ONLY way this pipeline
	// reaches one: it delegates to speech.ProviderRouter, so there is no second
	// routing engine here.
	Registry *ProviderRegistry

	// Intel analyses inbound audio. Required.
	Intel Intelligence

	// Planner decides what the dialogue does. Required.
	Planner Planner

	// Governor authorises speech. Required — there is no configuration in which
	// this pipeline speaks without a decision.
	Governor Governor

	// Generator produces the response. Required.
	Generator Generator

	// Output receives synthesised audio. Required.
	Output FrameSink

	// Tools is the governed-action gateway. Optional: a deployment with no
	// tools simply never calls one.
	//
	// It is the ONLY way an action leaves this layer, and it cannot be reached
	// without a governance decision — see governed.go.
	Tools *ToolGateway

	// Controller is Phase 11C's interruption seam, normally an
	// *audiobridge.Adapter over a speech.SpeechSession.
	//
	// OPTIONAL, AND ITS ABSENCE IS A REAL DEPLOYMENT. This pipeline drives
	// providers directly and owns its own generation guard, so it can interrupt
	// itself without one. What it cannot do without one is cancel a Phase 11C
	// session's synthesis, so a deployment that has one must wire it — and
	// audiointel already counts a missing controller as a configuration fault
	// rather than silence.
	Controller audiointel.SpeechController

	// FSM is the session's lifecycle state. Required.
	FSM *SessionFSM

	// Metrics and Publisher are optional observability.
	Metrics   *VoiceMetrics
	Publisher EventPublisher

	// Clock is injected for measurement. Nil means the system clock.
	Clock rt.Clock

	// Chunking configures sentence boundaries. Zero uses the telephony
	// baseline.
	Chunking speech.ChunkConfig

	// MaxPendingFrames bounds inbound audio awaiting analysis.
	MaxPendingFrames int

	// MaxPendingSegments bounds transcript segments awaiting forwarding.
	MaxPendingSegments int

	// MaxPendingAudio bounds synthesised frames awaiting delivery.
	//
	// THE SLOW-CONSUMER BOUND. A media sink that stalls must not be able to
	// accumulate a call's worth of audio in memory.
	MaxPendingAudio int

	// TurnTimeout bounds one whole turn.
	TurnTimeout time.Duration

	// Governance identity. Carried onto every decision.
	Actor    governance.ActorID
	Subject  governance.SubjectID
	Org      governance.OrgID
	Business governance.BusinessID

	// Tier names the model capability required. Required by the kernel.
	Tier rt.ModelTier

	// System is the system instruction for generation.
	System string

	// MaxOutputTokens bounds a response.
	MaxOutputTokens int

	// Observer receives transcript and lifecycle notifications. Optional.
	Observer PipelineObserver

	// History supplies the call's earlier exchanges for generation, oldest
	// first; the current utterance is appended after them. Optional: nil sends
	// the current utterance alone.
	//
	// Called on the turn's goroutine, so it must be safe for concurrent use
	// and must not block. What it returns is the caller's and the agent's
	// words: this package never logs, stores or publishes it, and copies it
	// rather than writing into it.
	History func() []rt.Message

	// MaxTranscriptChars bounds the caller's words given to the engine and
	// the model, in Unicode code points (D5); longer is cut at a boundary that
	// splits no user-perceived character (ClipText). The cut is recorded on
	// the TurnReport (TranscriptCut), NOT as the utterance's Truncated flag,
	// which tells the engine the caller was cut off mid-thought and makes it
	// ask them to repeat. Zero means unbounded.
	MaxTranscriptChars int

	// MaxResponseChars bounds what is spoken of one answer, in Unicode code
	// points (D5); at the bound the
	// model is stopped and the turn reports response_too_long. Zero means
	// unbounded (MaxOutputTokens still bounds the model).
	MaxResponseChars int

	// GenerateRetries is how many times a generation that fails to start is
	// retried within the turn. One that has started is never retried.
	GenerateRetries int

	// GenerateRetryBackoff is the wait before a retry. Zero uses the default.
	GenerateRetryBackoff time.Duration

	// MaxUtteranceDuration bounds one caller turn's recognition, measured on
	// Clock from the moment the turn's recogniser is open (straight after the
	// speech onset that opened the turn) to its final — the caller's whole
	// turn, pauses included (VA-9, D1). At the
	// deadline the caller's audio is ended (no further frame reaches the
	// recogniser) and the recogniser has RecognitionFinalGrace to finalise:
	//
	//   - a final within the grace runs the turn on what was heard, passed to
	//     the engine as COMPLETE (D2) and reported as RecognitionCut;
	//   - no final within it closes the stream and ends the turn as a
	//     timeout at the recognise stage: recognition_timeout if the
	//     recogniser produced anything, recognition_no_result (its failure,
	//     reported to the router) if it produced nothing (D3).
	//
	// Zero means no deadline. Otherwise it must lie within 5 s to 120 s.
	MaxUtteranceDuration time.Duration

	// RecognitionFinalGrace is how long the recogniser has to finalise after
	// the deadline ended its audio (D4). Zero means 2 s; at most 10 s.
	RecognitionFinalGrace time.Duration
}

// PipelineObserver watches the pipeline without being able to steer it.
//
// # Lengths and codes, never content
//
// A transcript is the caller's words and a response is the model's. Neither may
// reach a log, a metric label or an event — §17 and the event contract both say
// so. The observer receives the SEGMENT for partial forwarding because a
// consumer genuinely needs the text to display live captions, and that consumer
// is inside the process; nothing here writes it anywhere.
type PipelineObserver interface {
	// OnTranscript is called for every segment, partial and final, in arrival
	// order.
	OnTranscript(seg speech.TranscriptSegment)

	// OnResponseChunk is called for each chunk of generated text as it is
	// submitted for synthesis.
	OnResponseChunk(c speech.Chunk)

	// OnTurnComplete reports how a turn ended.
	OnTurnComplete(outcome TurnOutcome, reason string)
}

// TurnReportObserver is a PipelineObserver that also receives the full account
// of every turn (G10).
//
// The pipeline looks for it on the configured Observer. Each turn that opened
// produces exactly one report, on the turn's own goroutine, straight after
// OnTurnComplete. Reports are NOT ordered across turns: an interrupted turn can
// report after the turn that interrupted it (G9).
//
// A turn the session's end cut short is reported here as OutcomeCancelled,
// with the session's reason, and never to OnTurnComplete or the completed-turns
// metric: it did not complete.
type TurnReportObserver interface {
	PipelineObserver

	// OnTurnReport reports how a turn ended and what it did on the way.
	OnTurnReport(r TurnReport)
}

// TurnReport is how one turn ended and what it did on the way (G10).
//
// Codes and counts only, like every observer callback: never the caller's
// words or the model's.
type TurnReport struct {
	// Turn identifies the turn.
	Turn TurnID

	// Outcome and Reason are what OnTurnComplete reports for the turn.
	Outcome TurnOutcome
	Reason  string

	// Stage is where the turn ended: the stage that failed or timed out, or
	// otherwise the furthest one it reached.
	Stage PipelineStage

	// Transcribed reports that recognition produced a usable final transcript.
	Transcribed bool

	// Planned reports that the conversation engine received the utterance and
	// returned a plan. The engine then waits for the end of the agent's turn;
	// a turn that was not planned leaves it listening.
	Planned bool

	// Action is the engine's plan. Meaningful only when Planned: the zero
	// Action is respond.
	Action conversation.Action

	// FramesSpoken is how many audio frames the media sink accepted for the
	// turn.
	FramesSpoken uint64

	// TranscriptCut reports that the caller's words exceeded
	// MaxTranscriptChars and were cut before the engine and the model saw
	// them (VA-7).
	TranscriptCut bool

	// RecognitionCut reports that the caller was still talking at
	// MaxUtteranceDuration: the turn ran on what the recogniser had heard,
	// passed to the engine as complete (VA-9, D2). The caller's intent may
	// be incomplete; nothing was added to the words.
	RecognitionCut bool
}

func (c *PipelineConfig) validate() []string {
	return append(append(c.validateRequired(), c.validateBounds()...), c.validateDeadline()...)
}

// validateDeadline reports a recognition deadline or grace out of range (VA-9).
func (c *PipelineConfig) validateDeadline() []string {
	var problems []string
	if d := c.MaxUtteranceDuration; d != 0 && (d < minUtteranceDuration || d > maxUtteranceDuration) {
		problems = append(problems, fmt.Sprintf("MaxUtteranceDuration must be zero (no deadline) or within %s to %s",
			minUtteranceDuration, maxUtteranceDuration))
	}
	if g := c.RecognitionFinalGrace; g < 0 || g > maxRecognitionFinalGrace {
		problems = append(problems, fmt.Sprintf("RecognitionFinalGrace must lie within 0 to %s", maxRecognitionFinalGrace))
	}
	return problems
}

// validateRequired reports a missing or invalid identity, format or
// collaborator.
func (c *PipelineConfig) validateRequired() []string {
	var problems []string

	if !c.Session.Valid() {
		problems = append(problems, fmt.Sprintf("session %q is not a valid label", c.Session))
	}
	if c.Language == "" {
		problems = append(problems, "Language must be set; it selects the provider")
	}
	if err := c.Format.Validate(); err != nil {
		problems = append(problems, err.Error())
	}
	if c.Registry == nil {
		problems = append(problems, "Registry is required: it is how this pipeline "+
			"reaches the speech router, and there is no second routing engine here")
	}
	if c.Intel == nil {
		problems = append(problems, "Intel is required: voice activity and endpointing "+
			"are Phase 11D's and this package does not reimplement them")
	}
	if c.Planner == nil {
		problems = append(problems, "Planner is required: the dialogue decision is "+
			"Phase 10B's and must not be bypassed")
	}
	if c.Governor == nil {
		problems = append(problems, "Governor is required: there is no configuration "+
			"in which this pipeline speaks without a governance decision")
	}
	if c.Generator == nil {
		problems = append(problems, "Generator is required")
	}
	if c.Output == nil {
		problems = append(problems, "Output is required")
	}
	if c.FSM == nil {
		problems = append(problems, "FSM is required: pipeline state and session state "+
			"must not be able to disagree")
	}
	return problems
}

// validateBounds reports a non-positive bound, or a tier that invokes no model.
func (c *PipelineConfig) validateBounds() []string {
	var problems []string
	if c.MaxTranscriptChars < 0 || c.MaxResponseChars < 0 {
		problems = append(problems, "MaxTranscriptChars and MaxResponseChars must not be negative")
	}
	if c.GenerateRetries < 0 || c.GenerateRetryBackoff < 0 {
		problems = append(problems, "GenerateRetries and GenerateRetryBackoff must not be negative")
	}
	if c.MaxPendingFrames <= 0 {
		problems = append(problems, "MaxPendingFrames must be positive")
	}
	if c.MaxPendingSegments <= 0 {
		problems = append(problems, "MaxPendingSegments must be positive")
	}
	if c.MaxPendingAudio <= 0 {
		problems = append(problems, "MaxPendingAudio must be positive; an unbounded "+
			"queue in front of a slow media sink grows for the length of the call")
	}
	if c.TurnTimeout <= 0 {
		problems = append(problems, "TurnTimeout must be positive")
	}
	if !c.Tier.Valid() || c.Tier == rt.TierNone {
		problems = append(problems, "Tier must name a tier that invokes a model")
	}
	return problems
}

// ---------------------------------------------------------------------------
// The pipeline
// ---------------------------------------------------------------------------

// Pipeline is one session's live voice loop.
//
// Safe for concurrent use: media writes frames from the transport goroutine, a
// supervisor may cancel from another, and the turn machinery runs on its own.
type Pipeline struct {
	cfg   PipelineConfig
	clock rt.Clock
	m     *VoiceMetrics

	// generation is bumped on every cancellation and every turn boundary.
	//
	// THE STALE-OUTPUT GUARD. Audio synthesised for a turn the caller has
	// already talked over must never reach them, and the check cannot be "is
	// the stream closed" because a frame already in flight has passed that
	// point. Every outbound frame carries the generation it was produced for
	// and is dropped if that generation is no longer current.
	generation atomic.Uint64

	// ending is set by stop before its generation bump. A turn goroutine that
	// sees the generation move consults it to tell a call ending from a
	// barge-in: both supersede the turn, only one is an interruption.
	ending atomic.Bool

	frames chan media.Frame

	ctx    context.Context
	cancel context.CancelCauseFunc

	wg   sync.WaitGroup
	done chan struct{}

	startOnce sync.Once
	stopOnce  sync.Once

	// interrupts is this pipeline's audiointel.SpeechController.
	interrupts *interruptController

	// floor serialises every decision about who holds the floor: an
	// interruption taking it, and the turn goroutine starting to speak or
	// handing it back.
	//
	// Each of those is "look, then move" — the floor check and the generation
	// bump in [interruptController.Interrupt], the generation check and the
	// transition when a turn ends or first speaks. Unserialised, one side's
	// look and move straddled the other's, and the loser's move landed on a
	// state it never saw: an interruption bumped the generation and then had
	// its transition refused (a generation with no interruption behind it),
	// or an interrupted turn's late "turn complete" moved the NEXT turn back
	// to listening, which then failed that turn and left the caller
	// unanswered.
	//
	// Never held across media delivery or a wait on any goroutine that takes
	// it. The turn goroutine takes it only for a generation read and one
	// transition (whose state-change event the FSM publishes synchronously).
	floor sync.Mutex

	mu      sync.Mutex
	started bool
	failure error
	turnSeq uint64
	sttOpen speech.STTStream
	// sttTurn is the caller turn sttOpen belongs to, set with it; lastTurn is
	// the caller turn opened last. Both under mu (latency.go).
	sttTurn  TurnID
	lastTurn TurnID
	stale    uint64
	observer PipelineObserver

	// endReason is why the session is ending, set by stop before ending. A
	// turn the end cuts short reports it (G10).
	endReason string

	// speakSeq numbers speeches the agent starts itself (VA-5a).
	speakSeq uint64

	// closing is set, under mu, once the session's context has ended and
	// before its goroutines are waited for: Speak registers a goroutine only
	// while it is false.
	closing bool

	// unyieldingSpeech is the number of the non-interruptible speech holding
	// the floor, or zero. Per speech, not per generation: consecutive speeches
	// share a generation, and one's release must never clear the next one's
	// hold. Guarded by floor, not mu: the barge-in path reads it under floor.
	unyieldingSpeech uint64

	// The live turn's cancellable parts, so a barge-in can abandon them.
	// Held here rather than passed around because the interruption arrives on
	// the ingest goroutine, which has no other way to reach them.
	activeDispatcher *rt.Dispatcher
	activeTTS        speech.TTSStream
	activeTurnCancel context.CancelFunc

	// The caller-perceived latency's state (latency.go), under mu: the last
	// turn's end of speech, and the pumps that may answer it.
	eos        endOfSpeech
	responders map[TurnID]responder
}

// NewPipeline builds a pipeline. Nothing runs until Start.
func NewPipeline(cfg PipelineConfig) (*Pipeline, error) {
	if problems := cfg.validate(); len(problems) > 0 {
		return nil, &ConfigError{Problems: problems}
	}

	clock := cfg.Clock
	if clock == nil {
		clock = rt.SystemClock{}
	}
	m := cfg.Metrics
	if m == nil {
		m = NewVoiceMetrics()
	}
	// A ChunkConfig holds a slice, so it cannot be compared to its zero value.
	// MaxChars is the field that must be set for the chunker to work at all.
	if cfg.Chunking.MaxChars == 0 {
		cfg.Chunking = speech.DefaultChunkConfig()
	}

	p := &Pipeline{
		cfg:      cfg,
		clock:    clock,
		m:        m,
		frames:   make(chan media.Frame, cfg.MaxPendingFrames),
		done:     make(chan struct{}),
		observer: cfg.Observer,
	}
	p.interrupts = &interruptController{p: p}
	return p, nil
}

// Start begins the pipeline. Idempotent.
func (p *Pipeline) Start(ctx context.Context) error {
	var err error
	p.startOnce.Do(func() {
		p.ctx, p.cancel = context.WithCancelCause(ctx)

		p.mu.Lock()
		p.started = true
		p.mu.Unlock()

		if terr := p.cfg.FSM.To(p.ctx, StateListening, ReasonRequested); terr != nil { //nolint:contextcheck // p.ctx is derived from ctx just above; it is the session's lifetime
			err = terr
			p.cancel(terr)
			close(p.done)
			return
		}

		p.wg.Add(1)
		go p.ingest() //nolint:contextcheck // ingest runs for the session's lifetime on p.ctx, derived from ctx above

		go func() {
			// The context ends first — stop, or the caller of Start — and
			// only then are the goroutines counted down. Marked under mu so
			// Speak cannot add one to a group already being waited for.
			<-p.ctx.Done()
			p.mu.Lock()
			p.closing = true
			p.mu.Unlock()
			p.wg.Wait()
			close(p.done)
		}()
	})
	return err
}

// WriteFrame submits one inbound frame.
//
// # It reports backpressure rather than blocking
//
// This is called from the transport goroutine. Blocking here would stall the
// media reader, and a stalled media reader backs up into the carrier — the same
// reasoning speech.STTStream.Write documents. A dropped frame is a small,
// visible loss; a stalled carrier is a dropped call.
func (p *Pipeline) WriteFrame(f media.Frame) error {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()

	if !started {
		return fmt.Errorf("%w: the pipeline has not been started", ErrSessionClosed)
	}
	if p.cfg.FSM.Terminal() {
		return ErrSessionClosed
	}

	select {
	case <-p.ctx.Done():
		return ErrSessionClosed
	default:
	}

	select {
	case p.frames <- f:
		return nil
	case <-p.ctx.Done():
		return ErrSessionClosed
	default:
		p.m.Backpressure.Inc(string(StageAudioIn))
		p.m.DroppedChunks.Inc(string(StageAudioIn), ReasonQueueFull)
		return fmt.Errorf("%w: %d inbound frames queued", ErrBackpressure, p.cfg.MaxPendingFrames)
	}
}

// InvokeTool performs a governed action on behalf of the live turn.
//
// # It adds no authorisation of its own, and removes none
//
// Everything it does is bind the session's context and the current turn to the
// request; the decision is [ToolGateway.Invoke]'s, which is Phase 10E's. A
// pipeline that pre-screened intents here would be the second policy engine
// this phase is forbidden to build.
//
// The session's context governs, so a caller who hangs up or is barged in on
// cancels an action that has not yet been decided.
func (p *Pipeline) InvokeTool(ctx context.Context, intent ToolIntent) (ToolResult, error) {
	if p.cfg.Tools == nil {
		return ToolResult{}, fmt.Errorf(
			"%w: no governed-action gateway is wired for this session",
			ErrProviderUnavailable)
	}

	p.mu.Lock()
	started := p.started
	p.mu.Unlock()

	if !started {
		return ToolResult{}, fmt.Errorf("%w: the pipeline has not been started",
			ErrSessionClosed)
	}
	if p.cfg.FSM.Terminal() {
		return ToolResult{}, ErrSessionClosed
	}

	// Bound to the SESSION as well as the caller's context: an action must not
	// outlive the call it was requested for.
	bound, cancel := mergeCancel(ctx, p.ctx)
	defer cancel()

	return p.cfg.Tools.Invoke(bound, p.cfg.FSM.Turn(), intent)
}

// mergeCancel returns a context cancelled when either parent is.
//
// The context.WithCancel function takes one parent, and the two here are genuinely
// independent: the caller's own deadline, and the session ending underneath it.
func mergeCancel(a, b context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(a)

	stop := make(chan struct{})
	go func() {
		select {
		case <-b.Done():
			cancel()
		case <-ctx.Done():
		case <-stop:
		}
	}()

	return ctx, func() {
		close(stop)
		cancel()
	}
}

// Cancel stops the pipeline by request.
func (p *Pipeline) Cancel(reason string) error { return p.stop(StateCancelled, reason) }

// Disconnect stops the pipeline because the call ended.
//
// Distinct from Cancel because the session ends differently: a caller hanging
// up completed their call, and recording it as cancelled would make an ordinary
// ending look like an abort in every report that counts them.
func (p *Pipeline) Disconnect() error { return p.stop(StateCompleted, ReasonCallEnded) }

// Fail stops the pipeline on an unrecoverable fault.
func (p *Pipeline) Fail(reason string, cause error) error {
	p.note(cause)
	return p.stop(StateFailed, reason)
}

// stop moves the session to a terminal state and tears everything down.
func (p *Pipeline) stop(end SessionState, reason string) error {
	var err error
	p.stopOnce.Do(func() {
		// Before the bump, so a turn goroutine that sees the generation move
		// knows the call is ending and does not report it as an interruption.
		// Under mu, so Speak either registers its goroutine before this or
		// sees the call ending.
		p.mu.Lock()
		p.endReason = reason
		p.ending.Store(true)
		p.mu.Unlock()

		// The generation bump comes FIRST. Everything already synthesised for
		// the current turn becomes stale at this instant, so a frame in flight
		// cannot overtake the teardown and reach the caller after the session
		// ended.
		p.generation.Add(1)

		// And the turn's context straight after it — the second guard, armed
		// with the first, as abortActiveTurn does for a barge-in. A frame
		// already inside Deliver passed the generation check before the bump;
		// only this cancellation stops it. Left to the session cancel below,
		// it waited out the terminal transition, whose event the FSM publishes
		// synchronously, and a frame finishing delivery in that window reached
		// the caller after the call had ended.
		p.mu.Lock()
		cancelTurn := p.activeTurnCancel
		p.mu.Unlock()
		if cancelTurn != nil {
			cancelTurn()
		}

		err = p.cfg.FSM.To(context.Background(), end, reason)

		if p.cancel != nil {
			p.cancel(fmt.Errorf("%w: %s", ErrSessionClosed, reason))
		}

		p.mu.Lock()
		stream := p.sttOpen
		p.sttOpen = nil
		p.mu.Unlock()
		if stream != nil {
			_ = stream.Close() //nolint:errcheck // teardown: the session is stopping, and a close failure has no remedy
		}

		p.m.SessionsClosed.Inc(reason)
	})
	return err
}

// Done is closed when every goroutine has finished.
func (p *Pipeline) Done() <-chan struct{} { return p.done }

// Wait blocks until the pipeline has finished.
func (p *Pipeline) Wait() { <-p.done }

// Err returns the first fault the pipeline recorded, or nil.
func (p *Pipeline) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failure
}

// StaleFramesBlocked returns how many synthesised frames were withheld because
// their generation had been superseded.
func (p *Pipeline) StaleFramesBlocked() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stale
}

// Generation returns the current output generation.
func (p *Pipeline) Generation() uint64 { return p.generation.Load() }

func (p *Pipeline) note(err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure == nil {
		p.failure = err
	}
}

// noteTransition records a turn's refused transition as a fault — unless the
// call ended underneath the turn.
//
// A caller can hang up while their turn is mid-flight; the turn's next move is
// then refused because nothing follows a terminal state. That is ordinary at
// hang-up — [Pipeline.classifyTransitionRace] says the same of an opening turn
// — and recording it made Err report a fault for a call that simply ended. A
// refusal while the session is still live is still a fault, and still noted.
func (p *Pipeline) noteTransition(err error) {
	if errors.Is(err, ErrInvalidTransition) && p.cfg.FSM.Terminal() {
		return
	}
	p.note(err)
}

// ---------------------------------------------------------------------------
// Stage 1 — inbound audio and audio intelligence
// ---------------------------------------------------------------------------

// ingest analyses every inbound frame and drives recognition from what Phase
// 11D concludes.
//
// It makes no acoustic judgement of its own. Onset and endpoint both come from
// the Analysis, which is what keeps a second, divergent VAD out of this
// package.
func (p *Pipeline) ingest() {
	defer p.wg.Done()

	for {
		select {
		case <-p.ctx.Done():
			p.closeRecognition()
			return

		case f, ok := <-p.frames:
			if !ok {
				p.closeRecognition()
				return
			}
			if err := p.onFrame(f); err != nil {
				p.note(err)
				_ = p.stop(StateFailed, ReasonCrashed) //nolint:errcheck // the frame error just noted is the session's failure; stopping cannot change it
				return
			}
		}
	}
}

// onFrame handles one analysed frame.
func (p *Pipeline) onFrame(f media.Frame) error {
	state := audiointel.ConversationState{
		AgentSpeaking: p.cfg.FSM.State().AgentHoldsFloor(),
		Turn:          audiointel.TurnID(p.cfg.FSM.Turn()),
	}

	// Phase 11D's verdict, not ours — and the controller it may call is this
	// pipeline's orchestration, which runs INSIDE this Analyze call. By the time
	// it returns, an interruption has already invalidated the old generation and
	// returned the floor to the caller.
	//
	// The envelope stays nil: it is optional echo evidence and this package
	// does not instrument the outbound level.
	analysis, err := p.cfg.Intel.Analyze(p.ctx, f, state, p.interrupts, nil)
	if err != nil {
		if errors.Is(err, audiointel.ErrSessionClosed) {
			return nil
		}
		return fmt.Errorf("%w: audio intelligence: %s", ErrProviderFailed, errText(err))
	}

	// A speech onset opens a turn.
	if analysis.VAD.OnsetConfirmed && p.cfg.FSM.State() == StateListening {
		if err := p.beginTurn(); err != nil {
			if !errors.Is(err, errTurnRaceLost) {
				return err
			}
			// The session moved between the check above and the transition
			// inside beginTurn. No turn was opened; the next onset opens one.
			p.m.DroppedChunks.Inc(string(StageRecognise), ReasonStaleChunk)
		}
	}

	// Audio flows to the recogniser whenever one is open.
	p.mu.Lock()
	stream, streamTurn := p.sttOpen, p.sttTurn
	p.mu.Unlock()

	if stream != nil {
		switch err := stream.Write(f); {
		case err == nil:

		case errors.Is(err, speech.ErrBackpressure):
			// The recogniser is behind. Reported and counted; dropping one
			// frame degrades recognition slightly, whereas blocking here
			// would stall the carrier.
			p.m.Backpressure.Inc(string(StageRecognise))
			p.m.DroppedChunks.Inc(string(StageRecognise), ReasonQueueFull)

		case errors.Is(err, speech.ErrSpeechSessionClosed), errors.Is(err, speech.ErrSTTCancelled):
			// THE TURN THAT OWNED THIS RECOGNISER HAS ENDED, and this frame
			// arrived a moment too late.
			//
			// p.sttOpen is read under the mutex and written to outside it, so
			// turn teardown — which runs constantly during repeated barge-ins —
			// can close the stream in between. Losing that race costs one frame
			// of audio.
			//
			// It used to cost the CALL: every error that was not backpressure
			// failed the session, and Gate 4 caught it as "repeated barge-ins
			// ended the call". A stream closing underneath a frame is ordinary
			// during an interruption, not a fault.
			p.m.DroppedChunks.Inc(string(StageRecognise), ReasonStaleChunk)

		default:
			return fmt.Errorf("%w: writing audio: %s", ErrProviderFailed, errText(err))
		}
	}

	// The end of the caller's turn is Phase 11D's call too.
	if analysis.Endpoint.Confirmed && stream != nil {
		// The caller stopped speaking: the start of what they wait through
		// (latency.go).
		// Marked for the recogniser's own turn, read with it, never for
		// whatever turn the session has moved on to since.
		p.markEndOfSpeech(streamTurn)
		_ = stream.CloseSend() //nolint:errcheck // an end-of-audio signal; recognition's outcome is read from its results
	}
	return nil
}

// beginTurn opens recognition for a new caller turn.
func (p *Pipeline) beginTurn() error {
	provider, err := p.cfg.Registry.PickSTT(p.cfg.Language)
	if err != nil {
		// Unsupported language and no healthy provider are different facts and
		// the router already distinguishes them; the error is forwarded rather
		// than flattened.
		return fmt.Errorf("%w: recognition: %s", ErrProviderUnavailable, errText(err))
	}

	// The floor is checked, the turn named and the session moved in one step
	// under the floor lock. The agent can now take the floor from listening
	// too (Speak), and a turn that named itself first and then lost the floor
	// would have relabelled the agent's speech with a turn that never existed.
	turn, terr := p.openTurn()
	if terr != nil {
		return terr
	}

	stream, err := provider.OpenSTT(p.ctx, speech.STTConfig{
		Session:  speech.SessionID(p.cfg.Session),
		Turn:     speech.TurnID(turn),
		Language: p.cfg.Language,
		Format:   p.cfg.Format,
	})
	if err != nil {
		// A recogniser that could not open because the session had already
		// ended (STT-P1: a cancelled context) did not fail: its health must
		// not pay for the hang-up, and the call did not fail either — it
		// ended. A lost race, as for a refused transition (VA-8).
		if p.sessionEnding() {
			return fmt.Errorf("%w: the session ended while recognition opened", errTurnRaceLost)
		}
		p.m.ProviderFailures.Inc(string(provider.ID()), string(KindSTT), ReasonStartFailed)
		p.cfg.Registry.Report(ProviderID(provider.ID()), speech.OutcomeFailure)
		return fmt.Errorf("%w: opening recognition: %s", ErrProviderUnavailable, errText(err))
	}

	p.mu.Lock()
	p.sttOpen, p.sttTurn = stream, turn
	p.mu.Unlock()

	// The deadline starts with the recogniser, before the session is seen
	// transcribing: whoever observes the turn transcribing knows its deadline
	// is running (VA-9).
	dl := newRecognitionDeadline(p, stream, turn)

	if err := p.cfg.FSM.To(p.ctx, StateTranscribing, ReasonOK); err != nil {
		dl.stop()
		_ = stream.Close() //nolint:errcheck // the refused transition is the error reported; this stream never carried audio
		p.mu.Lock()
		if p.sttOpen == stream {
			p.sttOpen = nil
		}
		p.mu.Unlock()
		return p.classifyTransitionRace(err, StateSpeakingDetected)
	}

	p.m.TurnsStarted.Inc()

	p.wg.Add(1)
	go p.recognize(turn, provider.ID(), stream, dl)
	return nil
}

// openTurn names a caller turn and moves listening -> speaking_detected, under
// the floor lock.
func (p *Pipeline) openTurn() (TurnID, error) {
	p.floor.Lock()
	defer p.floor.Unlock()
	if got := p.cfg.FSM.State(); got != StateListening {
		return "", fmt.Errorf("%w: expected %s, found %s", errTurnRaceLost, StateListening, got)
	}
	p.mu.Lock()
	p.turnSeq++
	turn := TurnID(fmt.Sprintf("%s-t%d", p.cfg.Session, p.turnSeq))
	// A new turn: the last one's end of speech can no longer start a
	// measurement (latency.go).
	p.eos = endOfSpeech{}
	p.lastTurn = turn
	p.mu.Unlock()

	p.cfg.FSM.SetTurn(turn)
	if err := p.cfg.FSM.To(p.ctx, StateSpeakingDetected, ReasonOK); err != nil {
		return "", p.classifyTransitionRace(err, StateListening)
	}
	return turn, nil
}

// errTurnRaceLost reports that the session moved on between observing its
// state and acting on it.
//
// Not exported and never returned to a caller: it exists so onFrame can tell a
// lost race from a fault.
var errTurnRaceLost = errors.New("voice: the session moved on before the turn opened")

// classifyTransitionRace decides whether a refused transition is a lost race or
// a real invariant violation.
//
// # Why this is not "ignore ErrInvalidTransition"
//
// Swallowing every refused transition would hide a genuinely wrong state table,
// which is the one class of bug the Task 10 machine exists to make loud. The
// distinction is EVIDENCE: if the session is no longer in the state this
// transition was predicated on, something else legitimately moved it and this
// goroutine simply lost — benign. If it IS still in that state and the
// transition was still refused, the table and the code disagree, and that is a
// fault worth failing on.
func (p *Pipeline) classifyTransitionRace(err error, expected SessionState) error {
	if !errors.Is(err, ErrInvalidTransition) {
		return err
	}

	switch got := p.cfg.FSM.State(); {
	case got == expected:
		// Nothing moved, and the move was still refused. A real violation.
		return err

	case got.Terminal():
		// The call ended underneath this turn. Ordinary at hang-up.
		return fmt.Errorf("%w: the session ended (%s)", errTurnRaceLost, got)

	default:
		return fmt.Errorf("%w: expected %s, found %s", errTurnRaceLost, expected, got)
	}
}

// closeRecognition ends any open recognition stream.
func (p *Pipeline) closeRecognition() {
	p.mu.Lock()
	stream := p.sttOpen
	p.sttOpen = nil
	p.mu.Unlock()

	if stream != nil {
		_ = stream.Close() //nolint:errcheck // the turn's transcript is already final; a close failure has no remedy
	}
}

// ---------------------------------------------------------------------------
// Stage 2 — transcripts
// ---------------------------------------------------------------------------

// recognize forwards segments as they arrive and runs the turn on the final.
//
// # Partials are forwarded the moment they exist
//
// Not accumulated and released at the end. A partial's whole value is that it
// is early — it drives live captions and lets the layer above see that
// recognition is working — and a partial delivered alongside the final is a
// partial that did nothing.
func (p *Pipeline) recognize(turn TurnID, provider speech.ProviderID, stream speech.STTStream, dl *recognitionDeadline) {
	defer p.wg.Done()

	// Every turn that opened reports exactly once (G10). Deferred after
	// wg.Done, so it runs first: the report is made before Done can close.
	tr := newTurnTrack(turn)
	defer p.finishTurn(tr)

	// Measured from the recogniser opening, with the deadline, not from
	// whenever this goroutine was scheduled.
	started := dl.opened
	var (
		final       speech.TranscriptSegment
		haveFinal   bool
		finalAt     time.Time
		firstAt     time.Time
		partials    int
		firstIsSeen bool
		// heard is whether this turn's recogniser produced any words: a
		// recogniser that produced nothing but blanks produced nothing (D3).
		heard bool
	)

	// The recognition deadline (VA-9), started with the recogniser. Both its
	// timers run on the pipeline clock and are stopped on every exit.
	defer dl.stop()

	for {
		select {
		case <-p.ctx.Done():
			_ = stream.Close() //nolint:errcheck // the session is ending; a close failure has no remedy
			p.m.RecognitionSeconds.Observe(p.clock.Since(started).Seconds(), ReasonCancelled)
			return

		case <-dl.deadline():
			// The caller's turn has lasted MaxUtteranceDuration. Their
			// audio ends here; the recogniser finalises what it heard.
			dl.endAudio()

		case <-dl.grace():
			// The recogniser did not finish in the grace. The stream is closed
			// and never read again: anything it still delivers belongs to an
			// expired turn. A final it had already sent is what the caller
			// said, and the turn goes on with it (D2); with none, the turn has
			// timed out (D3).
			_ = stream.Close() //nolint:errcheck // the recogniser is abandoned; a close failure has no remedy
			p.m.RecognitionGraceExpiries.Inc()
			p.recognitionEnded(tr, turn, provider, stream, dl, recognised{
				final: final, haveFinal: haveFinal, finalAt: finalAt, heard: heard, started: started,
			})
			return

		case seg, ok := <-stream.Results():
			if !ok {
				p.recognitionEnded(tr, turn, provider, stream, dl, recognised{
					final: final, haveFinal: haveFinal, finalAt: finalAt, heard: heard, started: started,
				})
				return
			}

			// A segment for another session or turn is not this caller's
			// words: a provider that reuses one connection can deliver a
			// timed-out turn's late result on the next turn's stream (STT-P5,
			// VA-8). Dropped, never forwarded, never the final.
			if foreignSegment(seg, p.cfg.Session, turn) {
				p.m.DroppedChunks.Inc(string(StageRecognise), ReasonStaleChunk)
				continue
			}

			// The segment's arrival, stamped before it is forwarded: the
			// observer and the publish below are not the recogniser's time.
			now := p.clock.Now()

			if strings.TrimSpace(cleanText(seg.Text)) != "" {
				heard = true
			}

			if !firstIsSeen {
				firstIsSeen = true
				firstAt = now
				p.m.STTFirstPartial.Observe(firstAt.Sub(started).Seconds(), string(provider))
			}

			// FORWARDED IMMEDIATELY, partial or final.
			if p.observer != nil {
				p.observer.OnTranscript(seg)
			}
			segType := EventTranscriptPartial
			if seg.IsFinal {
				segType = EventTranscriptFinal
			}
			p.publish(VoiceEvent{
				Type:      segType,
				Session:   p.cfg.Session,
				Turn:      turn,
				Call:      p.cfg.Call,
				Provider:  ProviderID(provider),
				CharCount: len([]rune(seg.Text)),
				// The LENGTH, never the words.
				Confidence:    seg.Confidence,
				LatencyMicros: now.Sub(started).Microseconds(),
				At:            now,
			})

			if seg.IsFinal {
				// The turn uses the last final: its arrival ends the
				// recognition latency (latency.go).
				final, haveFinal, finalAt = seg, true, now
			} else {
				partials++
			}
		}
	}
}

// recognised is what a turn's recogniser produced, as its results ended.
type recognised struct {
	final     speech.TranscriptSegment
	haveFinal bool
	finalAt   time.Time // when the final the turn uses arrived
	heard     bool      // any words of this turn's arrived
	started   time.Time
}

// recognitionEnded decides the rest of a turn whose recogniser has finished.
func (p *Pipeline) recognitionEnded(
	tr *turnTrack, turn TurnID, provider speech.ProviderID, stream speech.STTStream,
	dl *recognitionDeadline, r recognised,
) {
	if dl.cut {
		// After the deadline the stream is no longer the
		// pipeline's open recogniser; it is closed here.
		_ = stream.Close() //nolint:errcheck // the recogniser has finished; a close failure has no remedy
	}
	// The recogniser finished. Whether it produced anything is what
	// decides the rest of the turn.
	// A FINAL THAT SAYS NOTHING IS NOT A TRANSCRIPT.
	//
	// A recogniser can end a stream with a final segment whose text
	// is blank — it believes it succeeded, which is why nothing
	// upstream reports an error. Treating that as a caller
	// utterance sends an empty question to the model, which answers
	// it, and the agent speaks unprompted at somebody who said
	// nothing. Indistinguishable from silence, and handled as
	// silence.
	r.final.Text = cleanText(r.final.Text) // untrusted: no control characters reach the engine or the model
	if !r.haveFinal || strings.TrimSpace(r.final.Text) == "" {
		p.noFinal(tr, provider, stream, dl, r)
		return
	}
	reason := ReasonOK
	if dl.cut {
		tr.recognitionCut()
		p.m.RecognitionDeadlines.Inc(ReasonRecognitionCut)
		reason = ReasonRecognitionCut
	}
	p.m.RecognitionSeconds.Observe(p.clock.Since(r.started).Seconds(), reason)
	p.observeRecognitionLatency(turn, r.finalAt, reason)
	p.m.STTFinal.Observe(p.clock.Since(r.started).Seconds(), string(provider))
	p.cfg.Registry.Report(ProviderID(provider), speech.OutcomeSuccess)
	p.runTurn(tr, turn, r.final)
}

// observeAnswerLatency records an answer's two latencies (VA-10c), measured,
// never budgets: the model's first token, by tier, and the voice's first frame
// — from the first clause handed to it to the first frame the media sink took
// — by provider. Nothing is recorded for a stage that never happened.
func (p *Pipeline) observeAnswerLatency(run answerRun) {
	if ttft := run.result.TimeToFirstToken; ttft > 0 {
		p.m.ModelFirstToken.Observe(ttft.Seconds(), p.cfg.Tier.String())
	}
	run.sink.mu.Lock()
	firstClause := run.sink.firstAt
	run.sink.mu.Unlock()
	if first := run.pumped.firstFrameAt; !firstClause.IsZero() && !first.IsZero() && !first.Before(firstClause) {
		p.m.TTSFirstAudio.Observe(first.Sub(firstClause).Seconds(), string(run.voice))
	}
}

// noFinal ends a turn whose recogniser finished without a usable final.
func (p *Pipeline) noFinal(
	tr *turnTrack, provider speech.ProviderID, stream speech.STTStream, dl *recognitionDeadline, r recognised,
) {
	took := p.clock.Since(r.started).Seconds()
	err := streamErr(stream)
	if dl.cut {
		// The caller was talking at the deadline and the recogniser finished
		// without a final: not silence, and — even if it reports its own
		// failure — a recognition timeout, so the caller hears AP-1 (D3). Its
		// error is still recorded.
		if err != nil {
			p.note(fmt.Errorf("%w: recognition after the deadline: %s", ErrProviderFailed, errText(err)))
		}
		p.recognitionExpired(tr, provider, r.heard, took)
		return
	}
	// UNLESS THE RECOGNISER SAYS IT FAILED (G10).
	//
	// Nothing at all is ambiguous: silence, or a recogniser that died. A
	// provider that reports its failure settles it, and a dead recogniser is a
	// fault, not a caller who said nothing.
	if err != nil {
		p.m.RecognitionSeconds.Observe(took, ReasonCrashed)
		p.failRecognition(tr, provider, err)
		return
	}
	p.m.RecognitionSeconds.Observe(took, ReasonEmptyTranscript)
	p.endEmpty(tr, ReasonEmptyTranscript)
}

// foreignSegment reports a segment stamped with another session or turn. An
// unstamped segment (which STT-1 already forbids) cannot be attributed and is
// let through.
func foreignSegment(seg speech.TranscriptSegment, session SessionID, turn TurnID) bool {
	return (seg.Session != "" && seg.Session != speech.SessionID(session)) ||
		(seg.Turn != "" && seg.Turn != speech.TurnID(turn))
}

// emptyTurn is endEmpty for a turn with no report, as a test drives it.
func (p *Pipeline) emptyTurn(reason string) { p.endEmpty(nil, reason) }

// endEmpty ends a turn that produced nothing to answer.
//
// Silence is not a failure. Routing it through StateFailed would make an
// ordinary pause look like an outage in every dashboard that counts them.
func (p *Pipeline) endEmpty(tr *turnTrack, reason string) {
	p.closeRecognition()
	// A caller who hangs up mid-utterance did not complete a turn. stop closes
	// the recognition stream after cancelling the session, so recognize can
	// arrive here from a hang-up as easily as from silence.
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	if err := p.cfg.FSM.To(p.ctx, StateListening, reason); err != nil {
		p.noteTransition(err)
	}
	p.endTurn(tr, OutcomeCompleted, reason, StageRecognise)
}

// failRecognition ends a turn whose recogniser reported a failure instead of a
// transcript (G10). The turn is lost; the call is not, as with any other
// provider fault mid-turn.
func (p *Pipeline) failRecognition(tr *turnTrack, provider speech.ProviderID, err error) {
	p.closeRecognition()
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	p.note(fmt.Errorf("%w: recognition: %s", ErrProviderFailed, errText(err)))
	p.m.ProviderFailures.Inc(string(provider), string(KindSTT), ReasonCrashed)
	if terr := p.cfg.FSM.To(p.ctx, StateListening, ReasonCrashed); terr != nil {
		p.noteTransition(terr)
	}
	p.endTurn(tr, OutcomeFailed, ReasonCrashed, StageRecognise)
}

// quietTurn ends a turn the engine chose not to answer (G10).
//
// A plan that is not "respond" produces no speech on this path. Ending the turn
// quietly is right: transfer, escalation and hangup are the layer above's to
// execute, and this pipeline inventing words for them would be it deciding
// policy. Reported as completed, with its own reason, so an answered turn and
// an unanswered one are no longer the same "ok".
func (p *Pipeline) quietTurn(tr *turnTrack) {
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	if err := p.cfg.FSM.To(p.ctx, StateListening, ReasonNoResponse); err != nil {
		p.noteTransition(err)
	}
	p.endTurn(tr, OutcomeCompleted, ReasonNoResponse, StagePlan)
}

// ---------------------------------------------------------------------------
// Stage 3 — plan, authorise, generate, synthesise
// ---------------------------------------------------------------------------

// runTurn takes a final transcript through the rest of the loop.
func (p *Pipeline) runTurn(tr *turnTrack, turn TurnID, final speech.TranscriptSegment) {
	p.closeRecognition()
	tr.transcribed()

	if err := p.cfg.FSM.To(p.ctx, StateThinking, ReasonOK); err != nil {
		p.noteTransition(err)
		return
	}

	ctx, cancel := context.WithTimeout(p.ctx, p.cfg.TurnTimeout)
	defer cancel()

	// A barge-in reaches this turn through here. Recorded so the interruption,
	// which arrives on the ingest goroutine, can end the turn without ending
	// the session.
	p.mu.Lock()
	p.activeTurnCancel = cancel
	p.mu.Unlock()

	// ---- the dialogue decision, which is not ours to make -----------------
	said, wasCut := p.boundTranscript(final.Text)
	tr.transcriptCut(wasCut)
	plan, err := p.cfg.Planner.Handle(conversation.Event{
		Kind: conversation.EventUtterance,
		// The recogniser's confidence travels with the words (G1,
		// confidence.go): without it the engine took every utterance for noise.
		Utterance: conversation.Utterance{Text: said, ASRConfidence: asrConfidence(final.Confidence)},
		Party:     conversation.PartyCaller,
	})
	if err != nil {
		p.note(fmt.Errorf("%w: conversation: %s", ErrProviderFailed, errText(err)))
		p.failTurn(tr, ReasonInvalidOutput, StagePlan)
		return
	}
	tr.planned(plan.Action)

	if plan.Action != conversation.ActionRespond {
		p.quietTurn(tr)
		return
	}

	// ---- authorisation, with no branch around it --------------------------
	decision := p.cfg.Governor.Decide(governance.Request{
		Action: governance.Action{
			Kind:      governance.ActionConversation,
			Operation: "speak",
			Resource:  "voice.response",
			// Speech to a caller cannot be unsaid.
			Reversibility: governance.ReversibleNever,
			// The caller's words are in the context this response is derived
			// from. The ATTRIBUTES carry no content — a classification, never
			// the sentence.
			Classification: governance.ClassPersonal,
		},
		Actor:    p.cfg.Actor,
		Subject:  p.cfg.Subject,
		Org:      p.cfg.Org,
		Business: p.cfg.Business,
		Session:  governance.SessionID(p.cfg.Session),
	})

	p.m.GovernanceDecisions.Inc(decision.Outcome.String())

	if !decision.Outcome.Permits() {
		p.endDenied(tr, turn, decision.Reason)
		return
	}

	// ---- synthesis opened BEFORE generation starts ------------------------
	//
	// So the first completed clause has somewhere to go the instant it exists.
	// Opening the voice after the first token arrives would put provider
	// startup on the critical path of every response.
	voice, err := p.cfg.Registry.PickTTS(p.cfg.Language)
	if err != nil {
		p.note(fmt.Errorf("%w: synthesis: %s", ErrProviderUnavailable, errText(err)))
		p.failTurn(tr, ReasonUnavailable, StageSynthesise)
		return
	}

	// The floor is taken and this turn's generation read in one step. Read
	// afterwards, an interruption landing in between would leave this turn
	// holding a generation that is already current again — and treating the
	// session as its own after the caller had taken it back.
	p.floor.Lock()
	err = p.cfg.FSM.To(p.ctx, StateSynthesizing, ReasonOK)
	generation := p.generation.Load()
	p.floor.Unlock()
	if err != nil {
		p.noteTransition(err)
		return
	}

	ttsStream, err := voice.OpenTTS(ctx, speech.TTSConfig{
		Session:  speech.SessionID(p.cfg.Session),
		Turn:     speech.TurnID(turn),
		Language: p.cfg.Language,
		Format:   p.cfg.Format,
		Prosody:  speech.DefaultProsody(),
	})
	if err != nil {
		// A voice that could not open because the turn had already ended —
		// its deadline, a barge-in or the call's end — did not fail, and its
		// health must not pay for it.
		if ctx.Err() == nil {
			p.m.ProviderFailures.Inc(string(voice.ID()), string(KindTTS), ReasonStartFailed)
			p.cfg.Registry.Report(ProviderID(voice.ID()), speech.OutcomeFailure)
			p.note(fmt.Errorf("%w: opening synthesis: %s", ErrProviderUnavailable, errText(err)))
		}
		p.failSynthesisIn(ctx, tr, generation, ReasonStartFailed, StageSynthesise)
		return
	}

	p.mu.Lock()
	p.activeTTS = ttsStream
	p.mu.Unlock()

	// The answer's first frame ends this turn's caller-perceived latency.
	p.expectResponse(turn, ResponseAnswer, turn)

	// The audio pump runs while generation is still going. Its result is read
	// only after audioDone closes.
	audioDone := make(chan struct{})
	var pumped pumpResult
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer close(audioDone)
		pumped = p.pumpAudio(ctx, turn, ttsStream, generation)
	}()

	// ---- generation, streamed into synthesis ------------------------------
	chunker, err := speech.NewChunker(p.cfg.Chunking)
	if err != nil {
		p.note(err)
		_ = ttsStream.Close() //nolint:errcheck // the failure just noted is the one reported; closing only releases the stream
		<-audioDone
		p.endSynthesis(tr, generation, OutcomeFailed, ReasonInvalidOutput, StageChunk)
		return
	}

	sink := &synthesisSink{
		pipeline:  p,
		chunker:   chunker,
		stream:    ttsStream,
		turn:      turn,
		started:   p.clock.Now(),
		limit:     p.cfg.MaxResponseChars,
		overLimit: make(chan struct{}),
	}

	// The caller's words go to the model as the user's, never into the
	// system instruction.
	dispatcher, err := p.generate(ctx, rt.GenerateSpec{
		SessionID:       rt.SessionID(p.cfg.Session),
		Tier:            p.cfg.Tier,
		System:          p.cfg.System,
		Messages:        p.messagesFor(said),
		MaxOutputTokens: p.cfg.MaxOutputTokens,
	}, sink)
	if err != nil {
		if ctx.Err() == nil { // as for the voice above
			p.note(fmt.Errorf("%w: generation: %s", ErrProviderFailed, errText(err)))
		}
		_ = ttsStream.Close() //nolint:errcheck // the failure just noted is the one reported; closing only releases the stream
		<-audioDone
		p.failSynthesisIn(ctx, tr, generation, ReasonUnavailable, StageGenerate)
		return
	}
	tr.reach(StageGenerate)

	p.mu.Lock()
	p.activeDispatcher = dispatcher
	p.mu.Unlock()

	cut := false
	select {
	case <-dispatcher.Done():
	case <-sink.overLimit:
		// The answer reached MaxResponseChars: nothing more will be spoken,
		// so the model is stopped rather than left to run on.
		dispatcher.Abort()
		<-dispatcher.Done()
	case <-ctx.Done():
		// A turn that ran out of time, was cancelled, or was barged in on.
		// Abort is the frozen mechanism and it is what the 20 ms budget is
		// measured against.
		dispatcher.Abort()
		<-dispatcher.Done()
		cut = true
	}

	// The sink closes the text side; audio may still be arriving.
	<-audioDone

	p.completeTurn(ctx, tr, dispatcher, ttsStream, generation, answerRun{
		sink: sink, pumped: pumped, cut: cut, result: dispatcher.Result(), voice: voice.ID(),
	})
}

// endDenied ends a turn governance refused to let the agent answer.
func (p *Pipeline) endDenied(tr *turnTrack, turn TurnID, reason string) {
	p.publish(VoiceEvent{
		Type:    EventGovernanceDenied,
		Session: p.cfg.Session, Turn: turn, Call: p.cfg.Call,
		Reason: ReasonDenied,
		At:     p.clock.Now(),
	})
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	if terr := p.cfg.FSM.To(p.ctx, StateListening, ReasonGovernanceDeny); terr != nil {
		p.noteTransition(terr)
	}
	p.endTurn(tr, OutcomeDenied, reason, StagePlan)
}

// messagesFor is what the model is sent for an utterance: the earlier exchanges
// the History port supplies, then the utterance.
func (p *Pipeline) messagesFor(utterance string) []rt.Message {
	var earlier []rt.Message
	if p.cfg.History != nil {
		earlier = p.cfg.History()
	}
	out := make([]rt.Message, 0, len(earlier)+1)
	out = append(out, earlier...)
	return append(out, rt.Message{Role: rt.RoleUser, Content: utterance})
}

// answerRun is what a turn's answer did, gathered for its outcome.
type answerRun struct {
	sink   *synthesisSink
	pumped pumpResult

	// cut reports that the turn's context ended generation before the model
	// finished.
	cut bool

	// voice is the synthesiser that spoke the answer, for its latency.
	voice speech.ProviderID

	// result is the model stream's own account of how it ended.
	result rt.StreamResult
}

// completeTurn releases a finished turn's dispatcher and synthesis stream, then
// moves the session on — unless the call is ending or a barge-in already ended
// the turn.
func (p *Pipeline) completeTurn(
	turnCtx context.Context, tr *turnTrack, dispatcher *rt.Dispatcher, ttsStream speech.TTSStream,
	generation uint64, run answerRun,
) {
	p.mu.Lock()
	if p.activeDispatcher == dispatcher {
		p.activeDispatcher = nil
	}
	if p.activeTTS == ttsStream {
		p.activeTTS = nil
	}
	p.mu.Unlock()

	tr.spoke(run.sink.Submitted(), run.pumped.delivered)
	p.observeAnswerLatency(run)

	if p.sessionEnding() {
		p.endCancelled(tr)
		return // the call is ending; stop makes the terminal transition
	}

	// A BARGE-IN ALREADY ENDED THIS TURN.
	//
	// The interruption bumped the generation and returned the floor to the
	// caller, synchronously, on the ingest goroutine. This turn must not now
	// announce itself complete or move a state machine that has already moved
	// on — listening -> listening is not a declared edge, and attempting it
	// would record an invalid transition for an interruption that worked.
	// A TURN ITS DEADLINE RECLAIMED TIMED OUT (G7).
	//
	// Reported as completed, a wedged provider looked like an answered caller
	// in every observer and metric. A barge-in also cancels the turn's context,
	// but with context.Canceled, and yieldFloor reports it first.
	//
	// A PROVIDER THAT FAILED THE ANSWER FAILED THE TURN (G10). A voice that
	// refused the text, died on its own, or media that would not take the
	// audio all used to end here as an answered turn.
	end := answerOutcome(turnCtx, ttsStream, run)
	interrupted, err := p.yieldFloor(generation, end.reason)
	if interrupted {
		if p.sessionEnding() {
			p.endCancelled(tr)
		} else {
			p.endInterrupted(tr)
		}
		return
	}
	// Recorded only now: a fault in a turn the caller interrupted is not one.
	p.note(end.fault)
	if err != nil {
		p.noteTransition(err)
		return
	}
	p.endTurn(tr, end.outcome, end.reason, end.stage)
}

// answerEnd is how a turn that reached synthesis ended, short of an
// interruption.
type answerEnd struct {
	outcome TurnOutcome
	reason  string
	stage   PipelineStage

	// fault is the provider failure to record, or nil.
	fault error
}

// answerOutcome decides how a turn that reached synthesis ended, short of an
// interruption: its deadline first, then whatever failed. It records nothing;
// the caller does, once it knows the turn was not interrupted.
func answerOutcome(turnCtx context.Context, ttsStream speech.TTSStream, run answerRun) answerEnd {
	sink, pumped := run.sink, run.pumped

	// THE DEADLINE CUT THE ANSWER SHORT — not merely passed by the time the
	// turn was wrapped up. An answer the caller heard in full, whose turn
	// expired a moment after the last frame, was not a timeout.
	cutByDeadline := run.cut || pumped.cut || run.result.Err != nil
	if timedOut(turnCtx) && cutByDeadline {
		return answerEnd{outcome: OutcomeTimeout, reason: ReasonTurnTimeout}
	}

	// A MODEL THAT FAILED MID-ANSWER failed the turn, whatever was spoken
	// before it did.
	if err := modelFailure(run.result); err != nil {
		return answerEnd{
			outcome: OutcomeFailed, reason: faultReason(err), stage: StageGenerate,
			fault: fmt.Errorf("%w: generation: %s", ErrProviderFailed, errText(err)),
		}
	}

	if err := sink.failure(); err != nil {
		return answerEnd{
			outcome: OutcomeFailed, reason: faultReason(err), stage: StageSynthesise,
			fault: fmt.Errorf("%w: synthesising: %s", ErrProviderFailed, errText(err)),
		}
	}
	if err := streamErr(ttsStream); err != nil {
		return answerEnd{
			outcome: OutcomeFailed, reason: faultReason(err), stage: StageSynthesise,
			fault: fmt.Errorf("%w: synthesis: %s", ErrProviderFailed, errText(err)),
		}
	}
	if pumped.err != nil {
		// Already recorded by the pump.
		return answerEnd{outcome: OutcomeFailed, reason: faultReason(pumped.err), stage: StageAudioOut}
	}
	if pumped.delivered == 0 {
		return unheardAnswer(sink, pumped)
	}
	if sink.wasBounded() {
		return answerEnd{outcome: OutcomeCompleted, reason: ReasonResponseTooLong}
	}
	return answerEnd{outcome: OutcomeCompleted, reason: ReasonOK}
}

// modelFailure returns the model stream's failure, or nil. An abort is a
// barge-in or the turn's end, not a failure.
func modelFailure(result rt.StreamResult) error {
	err := result.Err
	if err == nil || result.Aborted || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// unheardAnswer ends a planned answer that delivered no audio.
//
// AN ANSWER NOBODY HEARD WAS NOT AN ANSWER. The engine planned a response and
// nothing reached the caller, with no provider admitting to a fault: the model
// produced no text, or the voice took the text and returned no audio. Reported
// as completed, it was the same "ok" as a spoken answer.
func unheardAnswer(sink *synthesisSink, pumped pumpResult) answerEnd {
	if pumped.dropped > 0 {
		// Audio existed and the media leg was too far behind to take any of
		// it: the media's problem, not the voice's, and not a provider fault.
		return answerEnd{outcome: OutcomeFailed, reason: ReasonQueueFull, stage: StageAudioOut}
	}
	stage := StageSynthesise
	if sink.Submitted() == 0 {
		stage = StageGenerate
	}
	return answerEnd{
		outcome: OutcomeFailed, reason: ReasonInvalidOutput, stage: stage,
		fault: fmt.Errorf("%w: the answer produced no audio (%s)", ErrProviderFailed, stage),
	}
}

// timedOut reports whether a turn's own deadline has passed.
func timedOut(turnCtx context.Context) bool {
	return errors.Is(turnCtx.Err(), context.DeadlineExceeded)
}

// yieldFloor returns the session to listening at the end of a turn that took the
// floor — unless an interruption already did, which it reports.
//
// # One step, under the floor lock
//
// Checked and moved separately, the two orders both went wrong. An interruption
// landing between them had its own transition refused once this turn had moved
// the session — a generation bump with no interruption delivered. And a turn
// that read the generation just before an interruption, then resumed after the
// caller's NEXT turn had begun, moved that turn back to listening: transcribing
// and thinking both declare an edge to listening, so nothing refused it, and the
// next turn then failed on its own transition and never answered.
func (p *Pipeline) yieldFloor(generation uint64, reason string) (interrupted bool, err error) {
	p.floor.Lock()
	defer p.floor.Unlock()
	if p.generation.Load() != generation {
		return true, nil
	}
	return false, p.cfg.FSM.To(p.ctx, StateListening, reason)
}

// sessionEnding reports whether the call is ending or has ended: stop has begun,
// or the session context is gone. A turn that finds it so leaves the terminal
// transition to stop and reports nothing of its own.
func (p *Pipeline) sessionEnding() bool {
	return p.ending.Load() || p.ctx.Err() != nil
}

// endInterrupted records a turn that an interruption ended.
func (p *Pipeline) endInterrupted(tr *turnTrack) {
	p.endTurn(tr, OutcomeInterrupted, ReasonBargeIn, "")
}

// failSynthesis is endSynthesis for a turn with no report, as a test drives it.
func (p *Pipeline) failSynthesis(generation uint64, reason string) {
	p.endSynthesis(nil, generation, OutcomeFailed, reason, StageSynthesise)
}

// failSynthesisIn is endSynthesis for a fault that may be the turn's deadline.
// A provider that gave up because the turn ran out of time did not fail: the
// turn timed out (G7).
func (p *Pipeline) failSynthesisIn(
	turnCtx context.Context, tr *turnTrack, generation uint64, reason string, stage PipelineStage,
) {
	if timedOut(turnCtx) {
		p.endSynthesis(tr, generation, OutcomeTimeout, ReasonTurnTimeout, stage)
		return
	}
	p.endSynthesis(tr, generation, OutcomeFailed, reason, stage)
}

// endSynthesis is failTurn for a turn that already holds the floor: if an
// interruption has taken it back, the session is not this turn's to move.
func (p *Pipeline) endSynthesis(
	tr *turnTrack, generation uint64, outcome TurnOutcome, reason string, stage PipelineStage,
) {
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	interrupted, err := p.yieldFloor(generation, reason)
	if interrupted {
		if p.sessionEnding() {
			p.endCancelled(tr)
		} else {
			p.endInterrupted(tr)
		}
		return
	}
	if err != nil {
		p.noteTransition(err)
	}
	p.endTurn(tr, outcome, reason, stage)
}

// failTurn ends a turn on a fault without ending the session.
func (p *Pipeline) failTurn(tr *turnTrack, reason string, stage PipelineStage) {
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	// A failed turn returns the floor rather than killing the call: one
	// provider hiccup should not end a conversation the caller is still in.
	if err := p.cfg.FSM.To(p.ctx, StateListening, reason); err != nil {
		p.noteTransition(err)
	}
	p.endTurn(tr, OutcomeFailed, reason, stage)
}

// ---------------------------------------------------------------------------
// The streaming seam
// ---------------------------------------------------------------------------

// synthesisSink turns a live token stream into synthesis requests.
//
// # This is where "streaming" is either true or a lie
//
// runtime.Dispatcher calls Write for every chunk AS IT ARRIVES. Each call
// pushes text into the chunker, and the chunker returns a clause the moment one
// is provably complete — at which point it goes to the synthesiser, while the
// model is still producing the rest of the response.
//
// The alternative, collecting the response in Close and cutting it up there,
// would pass every test that only checks the audio came out right, and would
// cost the caller the whole generation latency in dead air.
type synthesisSink struct {
	pipeline *Pipeline
	chunker  *speech.Chunker
	stream   speech.TTSStream
	turn     TurnID
	started  time.Time

	mu        sync.Mutex
	submitted int
	closed    bool
	firstAt   time.Time

	// refused is the first chunk the synthesiser refused for a reason other
	// than backpressure (G10).
	refused error

	// The answer's bound (VA-7): limit is MaxResponseChars, chars what has
	// been admitted, bounded whether the limit was reached; overLimit closes
	// then, to stop the model.
	limit     int
	chars     int
	bounded   bool
	overLimit chan struct{}
	boundOnce sync.Once
}

// Compile-time proof that the frozen sink port is satisfied.
var _ rt.Sink = (*synthesisSink)(nil)

// Write receives one chunk of generated text.
func (s *synthesisSink) Write(c rt.Chunk) error {
	if c.Kind != rt.ChunkText || c.Text == "" {
		return nil
	}
	// Untrusted: no control characters reach the voice, and no more than
	// MaxResponseChars is spoken.
	text, full, next := s.admit(cleanText(c.Text))
	if full {
		s.endAtBound(text, next)
		return errResponseBounded
	}
	if text != "" {
		if err := s.submit(s.chunker.Push(text)); err != nil {
			return err
		}
	}
	return nil
}

// AcceptsThinking is false: INV-AI-10 forbids chain-of-thought reaching any
// user, and this sink's output is spoken to one.
func (s *synthesisSink) AcceptsThinking() bool { return false }

// Close flushes whatever the chunker still holds and ends the text stream.
func (s *synthesisSink) Close(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	if err == nil || errors.Is(err, rt.ErrAborted) {
		// The tail of the response is a real clause even though no terminator
		// ended it. Dropping it would clip the last words off every answer.
		if err == nil {
			_ = s.submit(s.chunker.Flush()) //nolint:errcheck // Close has no error result, and a sink failure must not fail the stream (see submit)
		}
	}
	_ = s.stream.CloseSend() //nolint:errcheck // as above: the end of text, with no caller to report to
}

// submit sends completed clauses to the synthesiser.
func (s *synthesisSink) submit(chunks []speech.Chunk) error {
	for _, c := range chunks {
		if err := s.stream.Synthesize(c); err != nil {
			if errors.Is(err, speech.ErrBackpressure) {
				s.pipeline.m.Backpressure.Inc(string(StageSynthesise))
				s.pipeline.m.DroppedChunks.Inc(string(StageSynthesise), ReasonQueueFull)
				continue
			}
			// Detaching this sink does not fail the stream — one slow or broken
			// consumer must not kill a live call for everything else. The turn
			// still reports it.
			s.noteRefusal(err)
			return fmt.Errorf("%w: synthesising: %s", ErrProviderFailed, errText(err))
		}

		s.mu.Lock()
		if s.submitted == 0 {
			// The first clause handed to the voice: the start of its
			// first-frame latency (observeAnswerLatency).
			s.firstAt = s.pipeline.clock.Now()
		}
		s.submitted++
		s.mu.Unlock()

		if s.pipeline.observer != nil {
			s.pipeline.observer.OnResponseChunk(c)
		}
	}
	return nil
}

// noteRefusal keeps the synthesiser's first refusal for the turn's report —
// unless the stream was closed under the sink: a barge-in, the turn's deadline
// or the call ending did that, and none of them is the voice failing.
func (s *synthesisSink) noteRefusal(err error) {
	if errors.Is(err, speech.ErrSpeechSessionClosed) || errors.Is(err, speech.ErrTTSCancelled) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused == nil {
		s.refused = err
	}
}

// failure returns the first refusal by the synthesiser, or nil.
func (s *synthesisSink) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused
}

// Submitted returns how many clauses reached the synthesiser.
func (s *synthesisSink) Submitted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.submitted
}

// ---------------------------------------------------------------------------
// Stage 4 — outbound audio
// ---------------------------------------------------------------------------

// pumpAudio moves synthesised frames to media, dropping superseded ones.
//
// # The stale-output guard lives here, and it is two guards
//
// A frame produced for a turn the caller has already talked over must never be
// delivered. Checking whether the stream is closed is not enough: a frame
// already read from it has passed that check.
//
// The first guard compares the generation the frame was produced for against
// the current one. That alone leaves a window — between the comparison and the
// sink accepting the frame, an interruption can land — and under load that
// window is real: it leaked exactly one frame in a full-package test run.
//
// The second guard closes it. Delivery carries the TURN's context, which
// [Pipeline.abortActiveTurn] cancels synchronously before the interruption
// returns, so a frame that wins the race against the generation check loses it
// against the context. The FrameSink contract says Deliver takes a context; a
// sink that ignores its cancellation can still play the one frame already
// handed to it, and that is the residual this design accepts rather than
// blocking the abort behind a slow media write.
func (p *Pipeline) pumpAudio(
	turnCtx context.Context, turn TurnID, stream speech.TTSStream, generation uint64,
) (result pumpResult) {
	defer func() { _ = stream.Close() }() //nolint:errcheck // the pump's outcome is decided by the frames it delivered; a close failure has no remedy
	defer p.forgetResponder(turn)

	spoke := false

	for {
		select {
		case <-p.ctx.Done():
			p.withholdQueued(stream, generation)
			return result

		case <-turnCtx.Done():
			// THE TURN'S OWN DEADLINE, not just the session's.
			//
			// A synthesiser that accepts text and produces nothing would
			// otherwise hold this goroutine — and the turn behind it — until the
			// whole CALL ended, because the audio channel never closes and the
			// session context is still live. The turn timeout exists precisely
			// so one wedged provider costs one answer rather than the call.
			p.withholdQueued(stream, generation)
			result.cut = true
			return result

		case frame, ok := <-stream.Audio():
			if !ok {
				return result
			}

			// Both guards, in the order that makes the window smallest: the
			// cheap comparison first, the context immediately before handover.
			if p.generation.Load() != generation || turnCtx.Err() != nil {
				p.withhold(1)
				continue
			}

			if !spoke {
				spoke = true
				superseded, err := p.startSpeaking(turnCtx, generation)
				if superseded {
					// Interrupted between the guard above and here. The
					// session is the caller's now; this frame is stale.
					p.withhold(1)
					continue
				}
				if err != nil {
					p.noteTransition(err)
					return result
				}
			}

			if err := p.cfg.Output.Deliver(turnCtx, frame); err != nil {
				if turnCtx.Err() != nil {
					// The turn was abandoned mid-handover. Not a delivery
					// failure — the frame was correctly refused.
					p.withhold(1)
					p.withholdQueued(stream, generation)
					result.cut = true
					return result
				}
				if errors.Is(err, ErrBackpressure) {
					// The media sink is behind. Counted and dropped rather than
					// queued: audio that arrives late is worse than audio that
					// does not arrive, because it plays over what came after it.
					p.m.Backpressure.Inc(string(StageAudioOut))
					p.m.DroppedChunks.Inc(string(StageAudioOut), ReasonQueueFull)
					result.dropped++
					continue
				}
				p.note(fmt.Errorf("%w: delivering audio: %s", ErrProviderFailed, errText(err)))
				result.err = err
				return result
			}
			if result.delivered == 0 {
				result.firstFrameAt = p.clock.Now()
				p.firstResponseFrame(turn, result.firstFrameAt)
			}
			result.delivered++
		}
	}
}

// startSpeaking moves the session to speaking for the turn's first frame, unless
// an interruption has superseded the turn — checked under the floor lock, so the
// answer cannot change before the transition is made. Unserialised, a turn that
// lost that race moved a session that was no longer its own, and the refusal
// was recorded as a pipeline fault.
func (p *Pipeline) startSpeaking(turnCtx context.Context, generation uint64) (superseded bool, err error) {
	p.floor.Lock()
	defer p.floor.Unlock()
	if p.generation.Load() != generation || turnCtx.Err() != nil {
		return true, nil
	}
	return false, p.cfg.FSM.To(p.ctx, StateSpeaking, ReasonOK) //nolint:contextcheck // the session state machine moves on the session's context; turnCtx is checked above only to detect supersession
}

// withhold records n synthesised frames that were never delivered because their
// generation had been superseded.
func (p *Pipeline) withhold(n uint64) {
	if n == 0 {
		return
	}
	p.mu.Lock()
	p.stale += n
	p.mu.Unlock()
	p.m.StaleChunksBlocked.Add(float64(n))
	p.m.DroppedChunks.Add(float64(n), string(StageAudioOut), ReasonStaleChunk)
}

// withholdQueued accounts for the audio a superseded turn leaves behind.
//
// # Abandoned is still withheld
//
// When the pump leaves on cancellation, frames the synthesiser already produced
// are still queued on the stream. They are withheld for exactly the reason the
// per-frame guard withholds one — their generation was superseded — and
// leaving them uncounted made StaleFramesBlocked depend on which case the
// pump's select happened to pick: an interruption that stopped forty frames
// could report zero.
//
// Only when the generation moved. A turn that merely timed out was not
// superseded, and its leftovers are not stale output.
//
// Non-blocking and bounded by the queue's capacity, so a producer that is
// still unwinding cannot hold the turn goroutine here.
func (p *Pipeline) withholdQueued(stream speech.TTSStream, generation uint64) {
	if p.generation.Load() == generation {
		return
	}
	audio := stream.Audio()
	var n uint64
	for i := 0; i < cap(audio); i++ {
		select {
		case _, ok := <-audio:
			if !ok {
				p.withhold(n)
				return
			}
			n++
			continue
		default:
		}
		break
	}
	p.withhold(n)
}

// publish emits an event without letting a broker failure affect the call.
func (p *Pipeline) publish(e VoiceEvent) {
	if p.cfg.Publisher == nil {
		return
	}
	_ = p.cfg.Publisher.Publish(p.ctx, e) //nolint:errcheck // EventPublisher: a publish error MUST NOT fail the operation that produced it
}
