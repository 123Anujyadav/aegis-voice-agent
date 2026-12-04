package voicesession

import (
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// ---------------------------------------------------------------------------
// The actor: every handler below runs on the session's one goroutine, in
// mailbox order. Nothing else touches the conversation, the window, the gate
// or the timers.
// ---------------------------------------------------------------------------

func (s *Session) handle(ev event) {
	switch e := ev.(type) {
	case evAnswered:
		s.onAnswered()
	case evHangup:
		s.finish(EndCallEnded)
	case evPlan:
		s.onPlan(e.req)
	case evTurn:
		s.onTurn(e.r)
	case evSpeak:
		s.onSpeak(e.r)
	case evState:
		s.onState(e.from, e.to, e.turn)
	case evChunk:
		// Clauses arrive trimmed; they are joined as they were spoken.
		if s.open != nil && s.open.action == conversation.ActionRespond && e.text != "" {
			if s.answer.Len() > 0 {
				s.answer.WriteByte(' ')
			}
			s.answer.WriteString(e.text)
		}
	case evSilence:
		s.onSilence(e.seq)
	case evClosure:
		s.onClosure(e.seq)
	default:
		// A mistyped send would otherwise be dropped silently, and whatever
		// waited on it would hang until a timeout. It is a defect: end the
		// call safely.
		s.finish(EndCrashed)
	}
}

// ---- call start and the announcement (R1, R2; G5; I1) -----------------------

func (s *Session) onAnswered() {
	if s.phase != phaseCreated {
		return
	}
	// THE ANNOUNCEMENT IS THE CALLER'S LAWFUL BASIS. With no approved
	// announcement the call is not screened: nothing starts, and nothing is
	// improvised.
	p, ok := s.cfg.Prompts.Prompt(PromptAnnouncement, 1)
	if !ok {
		s.finish(EndNoAnnouncement)
		return
	}
	// R1. The engine plans the opening turn and holds the floor (greeting).
	if _, err := s.conv.Handle(conversation.Event{Kind: conversation.EventStart}); err != nil {
		s.finish(EndCrashed)
		return
	}
	if err := s.pipe.Start(s.runCtx); err != nil {
		s.finish(EndCrashed)
		return
	}
	s.pipeLive = true
	go s.pumpFrames(s.runCtx)

	s.phase = phaseAnnouncing
	if !s.speak(p, PromptAnnouncement, false) {
		s.finish(EndAnnouncementFailed)
	}
}

// speak starts speech on the session's own initiative.
func (s *Session) speak(p Prompt, kind PromptKind, interruptible bool) bool {
	// The apology, the noise clarification and the fault-end answer the
	// caller's last utterance: their first frame ends its caller-perceived
	// latency (VA-10.1). The session's other speech is its own initiative.
	response := kind == PromptApology || kind == PromptClarifyNoise || kind == PromptFaultEnd
	turn, err := s.pipe.SpeakTurn(voice.SpeakRequest{ID: p.ID, Text: p.Text, Interruptible: interruptible, Response: response})
	if err != nil {
		return false
	}
	s.prompt = &promptRun{id: p.ID, kind: kind, turn: turn}
	s.summary.Prompts++
	s.summary.Spoken = append(s.summary.Spoken, p.ID)
	s.disarmSilence()
	return true
}

func (s *Session) onSpeak(r voice.SpeakReport) {
	pr := s.prompt
	if pr == nil || pr.id != r.ID {
		return
	}
	s.prompt = nil
	if r.Outcome == voice.OutcomeCancelled {
		return // the call is ending under it
	}

	switch pr.kind {
	case PromptAnnouncement:
		// Heard in full, or the call is not screened.
		if r.Outcome != voice.OutcomeCompleted {
			s.finish(EndAnnouncementFailed)
			return
		}
		// R2.
		if _, err := s.conv.Handle(conversation.Event{Kind: conversation.EventGreetingComplete}); err != nil {
			s.finish(EndCrashed)
			return
		}
		s.snapshot()
		s.phase = phaseConversing
		if p, ok := s.cfg.Prompts.Prompt(PromptOpening, 1); ok {
			s.speak(p, PromptOpening, true)
		}
		s.releaseHeld()
		s.armSilence()

	case PromptClarifyNoise:
		// Spoken on the engine's behalf: its turn closes now (R3), unless
		// the caller talked over it, which closed it already (R4).
		if s.open != nil && r.Outcome != voice.OutcomeInterrupted {
			s.closeTurn(false)
		}

	case PromptGoodbye, PromptSilenceEnd, PromptFaultEnd:
		if s.phase == phaseEnding {
			s.finish(s.summary.EndReason)
		}

	default: // opening, silence, apology: the engine never knew of them
		s.armSilence()
	}
}

// ---- caller turns and the turn-closure gate --------------------------------

// gated reports whether a caller's utterance must wait: the announcement is
// still being closed, or an engine-planned turn is not yet closed. Delivered
// now, the engine (still in greeting or speaking) would drop the caller's words
// as an overlap.
func (s *Session) gated() bool {
	return s.phase == phaseAnnouncing || s.open != nil || s.terminal != nil
}

func (s *Session) onPlan(req *planRequest) {
	switch {
	case s.phase >= phaseEnding:
		s.refuse(req, ErrSessionEnded)
	case s.gated():
		s.held = append(s.held, req)
	default:
		s.deliver(req)
	}
}

// deliver gives the engine a caller's utterance and replies with its plan.
func (s *Session) deliver(req *planRequest) {
	if !req.state.CompareAndSwap(planPending, planTaken) {
		return // the turn stopped waiting
	}
	s.silences = 0
	s.disarmSilence()

	plan, err := s.conv.Handle(req.event)
	req.reply <- planReply{plan: plan, err: err}
	if err != nil {
		// Never act on a plan the engine did not adopt.
		if s.conv.State().IsTerminal() {
			s.beginEnding(EndConversation, "")
		}
		return
	}
	s.summary.Utterances++

	switch state := s.conv.State(); {
	case state != conversation.StateSpeaking && !state.IsAwaiting() && !state.IsTerminal():
		// The engine planned to hold (waiting) or is somewhere this session
		// cannot follow. Left there it would treat every later utterance as
		// an overlap; it is returned to the caller instead.
		s.settle()
	case state.IsTerminal():
		// The engine ended, escalated or transferred as it planned. The
		// pipeline reports the quiet turn next; the call ends then.
		s.terminal = &terminalTurn{turn: req.turn, reason: endReasonFor(state)}
		s.armClosure()
	case state == conversation.StateSpeaking:
		s.open = &openTurn{
			turn: req.turn, action: plan.Action, expectation: plan.Expectation,
			utterance: req.event.Utterance.Text,
		}
		s.answer.Reset()
		s.armClosure()
	}
}

// settle returns an engine that is neither speaking, awaiting nor ended to the
// caller: speech-complete (declared from waiting), else a fault and the
// engine's own Recover(); if neither works, the call ends.
func (s *Session) settle() {
	_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventSpeechComplete}) //nolint:errcheck // the state, read next, decides
	if s.conv.State().IsAwaiting() {
		s.snapshot()
		return
	}
	_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventFault, Reason: "unfollowable_plan"}) //nolint:errcheck // as above
	_ = s.conv.Recover()                                                                                 //nolint:errcheck // as above
	if !s.conv.State().IsAwaiting() {
		s.beginEnding(EndCrashed, "")
	}
}

func endReasonFor(state conversation.State) string {
	switch state {
	case conversation.StateEscalated:
		return EndEscalated
	case conversation.StateTransferred:
		return EndTransferred
	default:
		return EndConversation
	}
}

// releaseHeld delivers held utterances, in arrival order, while the gate is
// open.
func (s *Session) releaseHeld() {
	for len(s.held) > 0 && !s.gated() && s.phase == phaseConversing {
		req := s.held[0]
		s.held[0] = nil
		s.held = s.held[1:]
		s.deliver(req)
	}
}

func (s *Session) refuse(req *planRequest, err error) {
	if req.state.CompareAndSwap(planPending, planTaken) {
		req.reply <- planReply{err: err}
	}
}

// ---- turn reports (R3, R7; G7, G8, G10) -------------------------------------

func (s *Session) onTurn(r voice.TurnReport) {
	s.countCuts(r)
	if r.Outcome == voice.OutcomeCancelled {
		return
	}
	if s.endedUnderTurn(r) {
		return
	}
	if t := s.terminal; t != nil && r.Turn == t.turn {
		s.terminal = nil
		s.beginEnding(t.reason, PromptGoodbye)
		return
	}
	o := s.open
	if o == nil || r.Turn != o.turn {
		s.onUnplannedTurn(r)
		return
	}

	switch r.Outcome {
	case voice.OutcomeCompleted:
		s.onCompleted(o, r.Reason)
	case voice.OutcomeTimeout:
		s.timedOut()
	case voice.OutcomeDenied:
		s.closeTurn(false)
	case voice.OutcomeFailed:
		s.recoverTurn()
	case voice.OutcomeInterrupted:
		// The report beat the state event: the same barge-in, once.
		s.bargeIn()
	}
}

// endedUnderTurn ends the call when a turn failed because the leg had already
// ended: its media refused the answer before the hang-up reached the mailbox
// (C9 is best-effort). That is the hang-up, not a provider fault, and nothing
// is said to a dead leg.
func (s *Session) endedUnderTurn(r voice.TurnReport) bool {
	if (r.Outcome != voice.OutcomeFailed && r.Outcome != voice.OutcomeTimeout) || !s.legGone() {
		return false
	}
	s.finish(EndCallEnded)
	return true
}

// timedOut closes a timed-out answer. G3, owner-approved: it closes like any
// other, and the engine's timeout is kept for call inactivity. It failed the
// caller, so it counts against the budget.
func (s *Session) timedOut() {
	s.summary.Timeouts++
	s.closeTurn(false)
	if s.phase == phaseConversing {
		s.chargeFault(FaultTimeout)
	}
}

// unplannedFailure accounts for a turn that failed before the engine planned.
func (s *Session) unplannedFailure(stage voice.PipelineStage) {
	if stage == voice.StagePlan {
		// The caller was heard but the plan never came (a plan timeout): it
		// failed the caller, so it counts against the budget.
		s.summary.LostTurns++
		s.chargeFault(FaultLostTurn)
		return
	}
	s.summary.RecognitionFaults++
}

// countCuts counts a report's cuts: the caller's words cut to their size, or
// the caller cut off by the recognition deadline. Codes only.
func (s *Session) countCuts(r voice.TurnReport) {
	if r.TranscriptCut {
		s.summary.TranscriptCuts++
	}
	if r.RecognitionCut {
		s.summary.RecognitionCuts++
	}
}

// onUnplannedTurn handles a report for a turn that is not the open one: a
// recognition that never reached the engine, or a late report for a turn a
// barge-in already closed (G9).
func (s *Session) onUnplannedTurn(r voice.TurnReport) {
	switch {
	case r.Outcome == voice.OutcomeFailed && !r.Planned:
		s.unplannedFailure(r.Stage)
	case r.Outcome == voice.OutcomeTimeout && !r.Planned && r.Stage == voice.StageRecognise:
		s.recognitionTimedOut(r.Reason)
	}
}

// recognitionTimedOut is D3: the recognition deadline ended a turn with no
// final. The caller hears AP-1. A recogniser that produced nothing at all has
// failed, and that is charged to the fault budget (so repeated failures end
// the call); one that was hearing the caller is not. A hang-up never reaches
// here: it is reported as a cancellation.
func (s *Session) recognitionTimedOut(reason string) {
	s.summary.RecognitionTimeouts++
	if reason == voice.ReasonRecognitionNoResult {
		s.summary.RecognitionNoResults++
		s.chargeFault(FaultRecognitionNoResult)
		return
	}
	s.apologise()
}

// onCompleted closes a completed planned turn: an answer (kept as context only
// if it was spoken in full), or a clarification to be said on the engine's
// behalf.
func (s *Session) onCompleted(o *openTurn, reason string) {
	switch {
	case o.action == conversation.ActionRespond:
		// A bounded answer was still spoken, and is kept as context.
		s.closeTurn(reason == voice.ReasonOK || reason == voice.ReasonResponseTooLong)
	case o.action == conversation.ActionClarify && o.expectation == conversation.ExpectNothing:
		s.clarify()
	default:
		// A confirm or ask plan needs approved labels to be spoken (G4); the
		// turn closes unspoken.
		s.closeTurn(false)
	}
}

// closeTurn sends R3 and, for an answered turn, keeps the exchange.
func (s *Session) closeTurn(answered bool) {
	o := s.open
	s.open = nil
	s.disarmClosure()
	_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventSpeechComplete}) //nolint:errcheck // a refusal leaves the engine where it was; the next event shows it
	if answered && o != nil {
		s.window.add(o.utterance, s.answer.String())
		s.publishHistory()
		s.summary.Answered++
	}
	s.answer.Reset()
	if state := s.conv.State(); state.IsTerminal() {
		// The plan just spoken was the conversation's last.
		s.beginEnding(endReasonFor(state), PromptGoodbye)
		return
	}
	s.snapshot()
	s.releaseHeld()
	s.armSilence()
}

// clarify speaks the approved repeat-request on the engine's behalf, then
// closes the turn when it has been said. With none approved, it closes now.
func (s *Session) clarify() {
	p, ok := s.cfg.Prompts.Prompt(PromptClarifyNoise, 1)
	if !ok || !s.speak(p, PromptClarifyNoise, true) {
		s.closeTurn(false)
		return
	}
	s.armClosure() // the clarification has its own time to be said
}

// recoverTurn is G8, owner-approved: R7, then the engine's own Recover(),
// which restores the last turn-boundary snapshot.
func (s *Session) recoverTurn() {
	s.open = nil
	s.disarmClosure()
	s.answer.Reset()
	s.summary.Faults++
	_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventFault, Reason: "provider"}) //nolint:errcheck // Recover below decides what follows
	_ = s.conv.Recover()                                                                        //nolint:errcheck // its outcome is the engine's state, read next
	if s.conv.State().IsTerminal() {
		s.beginEnding(EndEscalated, "")
		return
	}
	if s.chargeFault(FaultTurn) {
		return
	}
	s.snapshot()
	s.releaseHeld()
	s.armSilence()
}

// chargeFault counts a turn that failed the caller against the fault budget.
// Within it, the caller hears the apology; beyond it, the call ends with the
// fault-end prompt. It reports whether the call is ending.
//
// The kind is counted here, so the metric is exactly the budget's charges
// (VA-10 review M1).
func (s *Session) chargeFault(kind string) bool {
	s.charged++
	s.cfg.Metrics.charged(kind)
	if s.charged > s.cfg.FaultBudget {
		s.beginEnding(EndFaultBudget, PromptFaultEnd)
		return true
	}
	s.apologise()
	return false
}

// legGone reports whether the far end has hung up.
func (s *Session) legGone() bool {
	select {
	case <-s.cfg.Leg.HungUp():
		return true
	default:
		return false
	}
}

// bargeIn is R4: the caller talked over an engine-planned turn.
func (s *Session) bargeIn() {
	if s.open == nil {
		return
	}
	s.open = nil
	s.disarmClosure()
	s.answer.Reset()
	s.summary.BargeIns++
	_, _ = s.conv.Handle(conversation.Event{ //nolint:errcheck // a refusal leaves the engine where it was
		Kind: conversation.EventInterrupt, Interruption: conversation.InterruptionUser,
		Party: conversation.PartyCaller, Reason: "barge_in",
	})
	s.snapshot()
	s.releaseHeld()
}

func (s *Session) apologise() {
	if p, ok := s.cfg.Prompts.Prompt(PromptApology, 1); ok {
		s.speak(p, PromptApology, true)
	}
}

// ---- state changes: R4 and silence ------------------------------------------

func (s *Session) onState(from, to voice.SessionState, turn voice.TurnID) {
	switch {
	case to.Terminal():
		// The pipeline stopped on its own (a provider it cannot work
		// without, or an invariant): the call cannot go on, and the caller
		// must not be left in silence.
		if s.phase < phaseEnding {
			s.finish(EndPipelineStopped)
		}
	case to == voice.StateInterrupted:
		// R4 only for the engine-planned turn the event names: the open
		// turn's answer, or a clarification said on its behalf. A prompt of
		// the session's own was never the engine's; and an event for a turn a
		// report already closed must not interrupt the turn that followed it.
		if s.open == nil {
			return
		}
		onBehalf := s.prompt != nil && s.prompt.kind == PromptClarifyNoise && s.prompt.turn == turn
		if turn == s.open.turn || onBehalf {
			s.bargeIn()
		}
	case to == voice.StateListening:
		s.armSilence()
	case from == voice.StateListening:
		s.disarmSilence()
	}
}

// silent reports whether the floor is the caller's and nobody is talking.
func (s *Session) silent() bool {
	return s.phase == phaseConversing && s.open == nil && s.terminal == nil &&
		s.prompt == nil && s.fsm.State() == voice.StateListening
}

func (s *Session) armSilence() {
	if !s.silent() {
		return
	}
	s.disarmSilence()
	s.silence.seq++
	seq := s.silence.seq
	// On the session's clock, as the recognition deadline is: two separate
	// timers, never running at once — silence only while the floor is the
	// caller's and nobody is talking, the deadline only while they are (VA-9).
	timer, stop := s.clock.NewTimer(s.cfg.Silence.Window), make(chan struct{})
	s.silence.timer, s.silence.stop = timer, stop
	go func() {
		select {
		case <-timer.C():
			s.send(evSilence{seq: seq})
		case <-stop:
		}
	}()
}

func (s *Session) disarmSilence() {
	s.silence.seq++
	if s.silence.timer != nil {
		s.silence.timer.Stop()
		close(s.silence.stop)
		s.silence.timer, s.silence.stop = nil, nil
	}
}

// onSilence is G6, owner-approved: the engine is never told of silence; the
// session reprompts, then ends the call for inactivity.
func (s *Session) onSilence(seq uint64) {
	if seq != s.silence.seq || !s.silent() {
		return
	}
	s.silence.timer, s.silence.stop = nil, nil // fired: its goroutine has returned
	s.silences++
	if s.silences > s.cfg.Silence.Reprompts {
		s.endForInactivity()
		return
	}
	if p, ok := s.cfg.Prompts.Prompt(PromptSilence, s.silences); ok && s.speak(p, PromptSilence, true) {
		s.cfg.Metrics.reprompted()
		return
	}
	s.armSilence()
}

// endForInactivity ends a silent call. The engine's timeout is sent only from an
// awaiting state, where its edge is declared (G3); otherwise the call ends
// without it.
func (s *Session) endForInactivity() {
	if s.conv.State().IsAwaiting() {
		_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventTimeout, Reason: "inactivity"}) //nolint:errcheck // the call ends either way
	}
	s.beginEnding(EndInactivity, PromptSilenceEnd)
}

// ---- the closure backstop ---------------------------------------------------

func (s *Session) armClosure() {
	s.disarmClosure()
	s.closure.seq++
	seq := s.closure.seq
	s.closure.timer = time.AfterFunc(s.cfg.ClosureTimeout, func() { s.send(evClosure{seq: seq}) })
}

func (s *Session) disarmClosure() {
	s.closure.seq++
	if s.closure.timer != nil {
		s.closure.timer.Stop()
		s.closure.timer = nil
	}
}

// onClosure closes what no report closed: an open turn, a terminal turn, or a
// goodbye that never finished.
func (s *Session) onClosure(seq uint64) {
	if seq != s.closure.seq {
		return
	}
	s.closure.timer = nil
	switch {
	case s.phase == phaseEnding:
		s.finish(s.summary.EndReason)
	case s.open != nil:
		s.summary.ClosureTimeouts++
		s.closeTurn(false)
	case s.terminal != nil:
		t := s.terminal
		s.terminal = nil
		s.beginEnding(t.reason, "")
	}
}

// ---- recovery points and context -------------------------------------------

// snapshot marks a turn boundary the engine can Recover() to (G8).
func (s *Session) snapshot() {
	if !s.conv.State().IsTerminal() {
		s.conv.Context().TakeSnapshot("turn_boundary")
	}
}

// publishHistory hands the pipeline a fresh copy of the window.
func (s *Session) publishHistory() {
	msgs := s.window.messages()
	s.history.Store(&msgs)
}

// ---- ending -----------------------------------------------------------------

// beginEnding ends the call on the session's side, after an approved farewell
// if there is one.
func (s *Session) beginEnding(reason string, farewell PromptKind) {
	if s.phase >= phaseEnding {
		return
	}
	s.phase = phaseEnding
	s.summary.EndReason = reason
	s.disarmSilence()
	if farewell != "" {
		if p, ok := s.cfg.Prompts.Prompt(farewell, 1); ok && s.speak(p, farewell, false) {
			s.armClosure() // a backstop for a farewell that never reports
			return
		}
	}
	s.finish(reason)
}

// finish releases everything, once: the engine is told the call ended, the
// pipeline stops before the leg is released, every waiting caller turn is
// answered, the context is discarded.
func (s *Session) finish(reason string) {
	if s.phase == phaseEnded {
		return
	}
	if s.summary.EndReason == "" {
		s.summary.EndReason = reason
	}
	// Counted here, once (finish's body runs once): a call that ended through
	// beginEnding (fault budget, inactivity, the engine's end, escalation,
	// transfer) has its reason set already (VA-10 review H1).
	s.cfg.Metrics.ended(s.summary.EndReason)
	s.phase = phaseEnding
	s.disarmSilence()
	s.disarmClosure()

	if !s.conv.State().IsTerminal() {
		_, _ = s.conv.Handle(conversation.Event{Kind: conversation.EventHangup, Reason: reason}) //nolint:errcheck // the call is over either way
	}

	switch reason {
	case EndCancelled:
		_ = s.pipe.Cancel(voice.ReasonCancelled) //nolint:errcheck // stop is idempotent; the session is ending
	case EndCrashed:
		_ = s.pipe.Cancel(voice.ReasonCrashed) //nolint:errcheck // as above
	default:
		_ = s.pipe.Disconnect() //nolint:errcheck // as above
	}
	_ = s.cfg.Leg.Release() //nolint:errcheck // releasing an already-released leg is not a fault

	for _, req := range s.held {
		s.refuse(req, ErrSessionEnded)
	}
	s.held = nil
	s.drain()

	s.window.clear()
	s.history.Store(nil)
	s.answer.Reset()
	s.open, s.terminal, s.prompt = nil, nil, nil
	s.phase = phaseEnded
	close(s.done)
}

// drain keeps the mailbox moving until the pipeline has finished, so none of
// its goroutines is left waiting to report.
func (s *Session) drain() {
	if !s.pipeLive {
		return
	}
	limit := time.NewTimer(endingDrainLimit)
	defer limit.Stop()
	for {
		select {
		case ev := <-s.mailbox:
			if p, ok := ev.(evPlan); ok {
				s.refuse(p.req, ErrSessionEnded)
			}
		case <-s.pipe.Done():
			return
		case <-limit.C:
			return
		}
	}
}
