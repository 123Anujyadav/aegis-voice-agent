package voicesession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// Configuration
// ---------------------------------------------------------------------------

// Defaults. The silence timings follow the wording proposal and are pending
// owner approval; every one is configurable.
const (
	defaultSilenceWindow = 6 * time.Second
	defaultReprompts     = 2
	defaultPlanTimeout   = 2 * time.Second
	defaultClosureGrace  = 2 * time.Second
	defaultFaultBudget   = 2

	// One retry for a model that fails to start (PROVIDER-CONTRACTS.md §2).
	defaultGenerateRetries = 1
	// The longest a caller's turn may last before recognition is cut
	// (owner decision D1, VA-9). The recogniser then has the pipeline's
	// grace, 2 s by default (D4), to finalise.
	defaultMaxUtterance = 30 * time.Second
	// The recogniser's grace to finalise after the deadline (D4). The same
	// value as the pipeline's own default, applied here so the session's
	// effective configuration states it (VA-10).
	defaultRecognitionGrace = 2 * time.Second
	defaultMailboxSize      = 256

	// The drain limit bounds how long the session waits for the pipeline to
	// finish after the call ends.
	endingDrainLimit = 30 * time.Second
)

// SilencePolicy is how the session treats a caller who says nothing. The
// engine is never told of silence (G6, owner-approved alternative B): the
// session owns it.
type SilencePolicy struct {
	// Window is how long the caller may be silent, with the floor theirs,
	// before the session acts. It applies to EACH silent interval, not to
	// the whole sequence: the timer starts afresh whenever the floor returns
	// to the caller, including after every reprompt has been said. With the
	// defaults (6 s, 2 reprompts) a caller who never speaks hears SIL-1
	// after 6 s, SIL-2 6 s after SIL-1 ends, and SIL-END 6 s after SIL-2
	// ends: three intervals of silence, plus the time the prompts take. The
	// count resets when an utterance reaches the engine; noise and failed
	// recognition do not reset it.
	Window time.Duration

	// Reprompts is how many silent windows get a silence prompt; the window
	// after the last ends the call for inactivity. Zero means none, unless
	// the whole policy is zero, which is the default policy.
	Reprompts int
}

// Config configures one session. One Config, one call.
type Config struct {
	// Leg is the call's telephony side. Required.
	Leg CallLeg

	// Conversation is a begun, not yet started, engine conversation for this
	// call (voiceintel.Bridge in production). Required.
	Conversation *conversation.Conversation

	// Pipeline configures the voice pipeline. The session supplies Planner,
	// Observer, Output, FSM and History itself; setting any of them is an
	// error.
	Pipeline voice.PipelineConfig

	// Prompts holds approved wording. Nil means none is approved: the
	// session then refuses to screen (there is no announcement) and says
	// nothing on its own initiative.
	Prompts PromptLibrary

	// Window bounds the context window. Zero uses DefaultWindowLimits.
	Window WindowLimits

	// Silence is the silence policy. Zero uses the defaults.
	Silence SilencePolicy

	// PlanTimeout bounds how long a caller turn waits for the engine's plan,
	// including time held by the turn-closure gate.
	PlanTimeout time.Duration

	// ClosureTimeout bounds how long an engine-planned turn may stay open
	// without the report that closes it. Zero is the pipeline's turn
	// timeout plus a grace period.
	ClosureTimeout time.Duration

	// FaultBudget is how many turns that failed the caller a call survives:
	// a failed planned turn (recovered with EventFault, then Recover()), a
	// timed-out answer, or an utterance whose plan never came. Each within
	// the budget is apologised for; the next one ends the call with the
	// fault-end prompt. With the default of 2, the third ends the call. Zero
	// means the default; a negative value means none, so the first ends it.
	FaultBudget int

	// MailboxSize bounds the session's single event queue.
	MailboxSize int

	// TextCeiling, when set, is the service's voice.Config: its
	// MaxTranscriptChars and MaxResponseChars cap the pipeline's limits AFTER
	// the session's own defaults (1,000 per side) are applied, so the ceiling
	// only ever lowers them (owner decision D6, VA-10). Both must be positive.
	TextCeiling *voice.Config

	// Metrics, when set, receives the session's own measurements: calls
	// started and ended by reason, silence reprompts, and turns charged to the
	// fault budget by kind (VA-10c). Codes and counts only.
	Metrics *Metrics
}

// Effective is a session's configuration after every default is applied:
// what the call actually runs with. Codes and numbers only, so a service may
// log it at startup.
type Effective struct {
	MaxUtterance       time.Duration
	RecognitionGrace   time.Duration
	TurnTimeout        time.Duration
	PlanTimeout        time.Duration
	ClosureTimeout     time.Duration
	Silence            SilencePolicy
	Window             WindowLimits
	MaxTranscriptChars int // Unicode code points
	MaxResponseChars   int // Unicode code points
	FaultBudget        int
}

// End reasons: codes only.
const (
	EndCallEnded          = "call_ended"
	EndCancelled          = "cancelled"
	EndCrashed            = "crashed"
	EndNoAnnouncement     = "no_approved_announcement"
	EndAnnouncementFailed = "announcement_failed"
	EndInactivity         = "inactivity"
	EndConversation       = "conversation_ended"
	EndEscalated          = "escalated"
	EndTransferred        = "transferred"
	EndFaultBudget        = "fault_budget"
	EndPipelineStopped    = "pipeline_stopped"
)

// Summary is what a call did: codes and counts only, never words.
type Summary struct {
	EndReason         string
	Utterances        int // caller utterances the engine planned
	Answered          int // turns closed after a spoken answer
	BargeIns          int // engine-planned turns the caller talked over
	Faults            int // failed planned turns, each recovered or ending the call
	Timeouts          int // answers the turn timeout cut short
	RecognitionFaults int // failed turns before planning
	LostTurns         int // utterances whose plan never came (plan timeout)
	TranscriptCuts    int // utterances cut to MaxCharsPerSide before the engine and the model saw them
	// RecognitionCuts are turns the recognition deadline cut while the caller
	// was talking; each went on with what was heard, as complete (D2).
	RecognitionCuts int
	// RecognitionTimeouts are turns the deadline ended with no final; the
	// caller heard AP-1 (D3). RecognitionNoResults are those in which the
	// recogniser produced nothing at all: its failure, charged to the fault
	// budget.
	RecognitionTimeouts  int
	RecognitionNoResults int
	Prompts              int // speeches the session started itself
	// Spoken is the ID of every speech the session started, in order: codes
	// (for example "SIL-1.v1"), never words.
	Spoken          []string
	ClosureTimeouts int // planned turns closed by the session's own timeout
}

// ErrSessionEnded is returned to a caller turn when the call is over.
var ErrSessionEnded = errors.New("voicesession: the call has ended")

// ErrPlanTimeout is returned to a caller turn whose plan did not arrive in
// time; the turn fails, the call goes on.
var ErrPlanTimeout = errors.New("voicesession: the plan did not arrive in time")

// ---------------------------------------------------------------------------
// The session
// ---------------------------------------------------------------------------

type phase int

const (
	phaseCreated phase = iota
	phaseAnnouncing
	phaseConversing
	phaseEnding
	phaseEnded
)

// Session is one call's actor. Created per call, never reused.
type Session struct {
	cfg  Config
	conv *conversation.Conversation
	fsm  *voice.SessionFSM
	pipe *voice.Pipeline

	mailbox  chan event
	overflow chan struct{}
	done     chan struct{}
	runCtx   context.Context
	history  atomic.Pointer[[]rt.Message]
	runOnce  atomic.Bool
	pipeLive bool

	// Everything below is owned by the actor goroutine.
	phase    phase
	open     *openTurn
	terminal *terminalTurn
	held     []*planRequest
	prompt   *promptRun
	answer   strings.Builder
	window   *window
	silence  clockSlot
	clock    rt.Clock // the pipeline's: the silence timer and the recognition deadline share it

	effective Effective // set once in New, read-only after
	silences  int
	charged   int // turns that failed the caller, against FaultBudget
	closure   timerSlot
	summary   Summary
}

// openTurn is an engine-planned turn not yet closed: the engine is speaking.
type openTurn struct {
	turn        voice.TurnID
	action      conversation.Action
	expectation conversation.Expectation
	utterance   string
}

// terminalTurn is a turn whose plan ended the conversation.
type terminalTurn struct {
	turn   voice.TurnID
	reason string
}

// promptRun is speech the session started itself.
type promptRun struct {
	id   string
	kind PromptKind
	turn voice.TurnID // the pipeline's name for the speech
}

type timerSlot struct {
	seq   uint64
	timer *time.Timer
}

// clockSlot is a timer on the session's clock, which tests control. Closing
// stop releases the goroutine that waits on it.
type clockSlot struct {
	seq   uint64
	timer rt.Timer
	stop  chan struct{}
}

// Effective returns the configuration the session runs with, every default
// applied. Safe to call at any time; it never changes after New.
func (s *Session) Effective() Effective { return s.effective }

// pipelineDefaults is the pipeline configuration with the session's defaults
// applied where the configuration leaves a value zero.
func pipelineDefaults(cfg Config) voice.PipelineConfig {
	pc := cfg.Pipeline
	// A caller's turn is bounded (D1).
	if pc.MaxUtteranceDuration == 0 {
		pc.MaxUtteranceDuration = defaultMaxUtterance
	}
	// Untrusted text is bounded like the context window's sides, and a model
	// that fails to start gets one retry (PROVIDER-CONTRACTS.md).
	if pc.MaxTranscriptChars == 0 {
		pc.MaxTranscriptChars = cfg.Window.MaxCharsPerSide
	}
	if pc.MaxResponseChars == 0 {
		pc.MaxResponseChars = cfg.Window.MaxCharsPerSide
	}
	if pc.GenerateRetries == 0 {
		pc.GenerateRetries = defaultGenerateRetries
	}
	if pc.RecognitionFinalGrace == 0 {
		pc.RecognitionFinalGrace = defaultRecognitionGrace
	}
	// The service's ceiling comes last, so it can only lower a limit (D6).
	if cfg.TextCeiling != nil {
		pc = cfg.TextCeiling.ApplyTextCeiling(pc)
	}
	return pc
}

// New builds a session and its pipeline. Nothing runs until Run.
func New(cfg Config) (*Session, error) {
	if cfg.Leg == nil || cfg.Conversation == nil {
		return nil, errors.New("voicesession: Leg and Conversation are required")
	}
	if cfg.Conversation.State() != conversation.StateIdle {
		return nil, fmt.Errorf("voicesession: the conversation is %s, want idle", cfg.Conversation.State())
	}
	if p := cfg.Pipeline; p.Planner != nil || p.Observer != nil || p.Output != nil || p.FSM != nil || p.History != nil {
		return nil, errors.New("voicesession: the session supplies Planner, Observer, Output, FSM and History")
	}
	if c := cfg.TextCeiling; c != nil && (c.MaxTranscriptChars <= 0 || c.MaxResponseChars <= 0) {
		return nil, errors.New("voicesession: the text ceiling's MaxTranscriptChars and MaxResponseChars must be positive")
	}
	applyDefaults(&cfg)

	s := &Session{
		cfg:      cfg,
		conv:     cfg.Conversation,
		mailbox:  make(chan event, cfg.MailboxSize),
		overflow: make(chan struct{}, 1),
		done:     make(chan struct{}),
		window:   newWindow(cfg.Window),
		clock:    cfg.Pipeline.Clock,
	}
	if s.clock == nil {
		s.clock = rt.SystemClock{}
	}

	fsm, err := voice.NewSessionFSM(voice.FSMConfig{
		Session:   cfg.Pipeline.Session,
		Call:      cfg.Pipeline.Call,
		Clock:     cfg.Pipeline.Clock,
		Metrics:   cfg.Pipeline.Metrics,
		Publisher: &statePublisher{s: s, inner: cfg.Pipeline.Publisher},
	})
	if err != nil {
		return nil, err
	}
	s.fsm = fsm

	pc := pipelineDefaults(cfg)
	s.effective = Effective{
		MaxUtterance: pc.MaxUtteranceDuration, RecognitionGrace: pc.RecognitionFinalGrace,
		TurnTimeout: pc.TurnTimeout, PlanTimeout: cfg.PlanTimeout, ClosureTimeout: cfg.ClosureTimeout,
		Silence: cfg.Silence, Window: cfg.Window,
		MaxTranscriptChars: pc.MaxTranscriptChars, MaxResponseChars: pc.MaxResponseChars,
		FaultBudget: cfg.FaultBudget,
	}
	pc.Planner = s
	pc.Observer = s
	pc.Output = cfg.Leg.Output()
	pc.FSM = fsm
	pc.History = s.historyMessages
	pipe, err := voice.NewPipeline(pc)
	if err != nil {
		return nil, err
	}
	s.pipe = pipe
	return s, nil
}

func applyDefaults(cfg *Config) {
	if cfg.Prompts == nil {
		cfg.Prompts = noPrompts{}
	}
	// Each limit on its own: a partly set window must not be one with a cap
	// of zero.
	def := DefaultWindowLimits()
	if cfg.Window.MaxExchanges <= 0 {
		cfg.Window.MaxExchanges = def.MaxExchanges
	}
	if cfg.Window.MaxChars <= 0 {
		cfg.Window.MaxChars = def.MaxChars
	}
	if cfg.Window.MaxCharsPerSide <= 0 {
		cfg.Window.MaxCharsPerSide = def.MaxCharsPerSide
	}
	// A zero policy is the default one. Otherwise Reprompts means what it
	// says, zero included.
	if cfg.Silence == (SilencePolicy{}) {
		cfg.Silence = SilencePolicy{Window: defaultSilenceWindow, Reprompts: defaultReprompts}
	}
	if cfg.Silence.Window <= 0 {
		cfg.Silence.Window = defaultSilenceWindow
	}
	if cfg.Silence.Reprompts < 0 {
		cfg.Silence.Reprompts = 0
	}
	if cfg.PlanTimeout <= 0 {
		cfg.PlanTimeout = defaultPlanTimeout
	}
	if cfg.ClosureTimeout <= 0 {
		cfg.ClosureTimeout = cfg.Pipeline.TurnTimeout + defaultClosureGrace
	}
	switch {
	case cfg.FaultBudget == 0:
		cfg.FaultBudget = defaultFaultBudget
	case cfg.FaultBudget < 0:
		cfg.FaultBudget = 0
	}
	if cfg.MailboxSize <= 0 {
		cfg.MailboxSize = defaultMailboxSize
	}
}

// Pipeline returns the session's pipeline, for observation only.
func (s *Session) Pipeline() *voice.Pipeline { return s.pipe }

// Done is closed when the session has ended and released everything.
func (s *Session) Done() <-chan struct{} { return s.done }

// Run is the actor. It blocks until the call is over and returns what the call
// did. A session runs once.
func (s *Session) Run(ctx context.Context) (Summary, error) {
	if !s.runOnce.CompareAndSwap(false, true) {
		return Summary{}, errors.New("voicesession: a session runs once")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.runCtx = runCtx
	s.cfg.Metrics.started()

	go s.watchLeg(runCtx)

	for s.phase != phaseEnded {
		select {
		// The pipeline tears itself down on its own context by design (stop
		// must work after the caller's context has ended), hence the nolints.
		case ev := <-s.mailbox:
			s.handle(ev) //nolint:contextcheck // see above
		case <-s.overflow:
			s.finish(EndCrashed) //nolint:contextcheck // see above
		case <-runCtx.Done():
			s.finish(EndCancelled) //nolint:contextcheck // see above
		}
	}
	return s.summary, nil
}

// watchLeg turns the leg's signals into mailbox events.
func (s *Session) watchLeg(ctx context.Context) {
	select {
	case <-s.cfg.Leg.Answered():
		if !s.send(evAnswered{}) {
			return
		}
	case <-s.cfg.Leg.HungUp():
		s.send(evHangup{})
		return
	case <-ctx.Done():
		return
	}
	select {
	case <-s.cfg.Leg.HungUp():
		s.send(evHangup{})
	case <-ctx.Done():
	}
}

// pumpFrames moves the caller's audio into the pipeline. A frame the pipeline
// refuses (backpressure, or the call ending) is dropped: blocking here would
// back up into the carrier.
func (s *Session) pumpFrames(ctx context.Context) {
	frames := s.cfg.Leg.Frames()
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				return
			}
			_ = s.pipe.WriteFrame(f) //nolint:errcheck // refusals are counted by the pipeline; see above
		case <-ctx.Done():
			return
		case <-s.pipe.Done():
			return
		}
	}
}

// ---------------------------------------------------------------------------
// The mailbox
// ---------------------------------------------------------------------------

// event is anything the actor's mailbox carries: one of the ev* types below.
// The actor's switch ignores anything else.
type event = any

type (
	evAnswered struct{}
	evHangup   struct{}
	evPlan     struct{ req *planRequest }
	evTurn     struct{ r voice.TurnReport }
	evSpeak    struct{ r voice.SpeakReport }
	evState    struct {
		from, to voice.SessionState
		turn     voice.TurnID
	}
	evChunk   struct{ text string }
	evSilence struct{ seq uint64 }
	evClosure struct{ seq uint64 }
)

// send queues an event, waiting for room, unless the session has ended. For
// goroutines that may wait: the pipeline's turn and speech goroutines, timers
// and the leg watcher. While the call ends, the actor keeps draining the
// mailbox until the pipeline has finished, so no such sender is left waiting.
func (s *Session) send(ev event) bool {
	select {
	case s.mailbox <- ev:
		return true
	case <-s.done:
		return false
	}
}

// post queues an event without ever waiting. For the state-change hook, which
// runs on the pipeline's ingest goroutine while it holds the floor: blocking
// there would stall the call's audio. A full mailbox is a fault: the session
// ends safely rather than lose an event the ordering depends on.
func (s *Session) post(ev event) {
	select {
	case s.mailbox <- ev:
	default:
		select {
		case s.overflow <- struct{}{}:
		default:
		}
	}
}

// statePublisher sees every state change the session FSM publishes, in order.
type statePublisher struct {
	s     *Session
	inner voice.EventPublisher
}

// Publish forwards a state change to the actor without waiting, then to the
// configured publisher.
func (p *statePublisher) Publish(ctx context.Context, e voice.VoiceEvent) error {
	if e.Type == voice.EventStateChanged {
		p.s.post(evState{from: e.From, to: e.To, turn: e.Turn})
	}
	if p.inner == nil {
		return nil
	}
	return p.inner.Publish(ctx, e)
}

// ---------------------------------------------------------------------------
// The pipeline's ports: planner and observer
// ---------------------------------------------------------------------------

const (
	planPending int32 = iota
	planTaken
	planAbandoned
)

// planRequest is a caller utterance waiting for the engine's plan.
type planRequest struct {
	event conversation.Event
	turn  voice.TurnID
	reply chan planReply
	state atomic.Int32
}

type planReply struct {
	plan conversation.Plan
	err  error
}

// Handle is voice.Planner: the pipeline's turn goroutine asks the actor for
// the engine's plan, and waits — bounded by PlanTimeout, gate time included.
func (s *Session) Handle(e conversation.Event) (conversation.Plan, error) {
	req := &planRequest{event: e, turn: s.fsm.Turn(), reply: make(chan planReply, 1)}
	if !s.send(evPlan{req: req}) {
		return conversation.Plan{}, ErrSessionEnded
	}
	timer := time.NewTimer(s.cfg.PlanTimeout)
	defer timer.Stop()
	select {
	case r := <-req.reply:
		return r.plan, r.err
	case <-timer.C:
		if req.state.CompareAndSwap(planPending, planAbandoned) {
			return conversation.Plan{}, ErrPlanTimeout
		}
	case <-s.done:
		if req.state.CompareAndSwap(planPending, planAbandoned) {
			return conversation.Plan{}, ErrSessionEnded
		}
	}
	// The actor took the request before it was abandoned: its reply follows.
	r := <-req.reply
	return r.plan, r.err
}

// OnTranscript is part of voice.PipelineObserver. The session needs only the
// final transcript, which arrives through Handle.
func (s *Session) OnTranscript(speech.TranscriptSegment) {}

// OnResponseChunk collects the answer's text for the context window.
func (s *Session) OnResponseChunk(c speech.Chunk) { s.send(evChunk{text: c.Text}) }

// OnTurnComplete is part of voice.PipelineObserver; the report carries more.
func (s *Session) OnTurnComplete(voice.TurnOutcome, string) {}

// OnTurnReport queues a turn's report.
func (s *Session) OnTurnReport(r voice.TurnReport) { s.send(evTurn{r: r}) }

// OnSpeakReport queues a speech's report.
func (s *Session) OnSpeakReport(r voice.SpeakReport) { s.send(evSpeak{r: r}) }

// historyMessages is the pipeline's History port: the window as last
// published by the actor, read on a turn goroutine without a lock.
func (s *Session) historyMessages() []rt.Message {
	if p := s.history.Load(); p != nil {
		return *p
	}
	return nil
}
