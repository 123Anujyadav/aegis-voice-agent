package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/callscreen/callscreen-platform/packages/go/governance"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// Speech the agent starts itself (VA-5a)
// ---------------------------------------------------------------------------
//
// A caller's turn ends in speech the model generated. Some speech is not an
// answer to anything: what the agent says first, and what an orchestrator says
// when the caller has not asked. Speak is that path. It synthesises fixed text
// with no model call, under the same governance, floor, barge-in and
// stale-audio rules as an answer.
//
// THE WORDS ARE THE CALLER'S BUSINESS, NOT THIS PACKAGE'S. Speak takes text
// from its caller and never invents, stores, logs, publishes or reports it. What
// may be said to a caller is an owner decision
// (docs/voice/G4-G5-CALLER-WORDING-PROPOSAL.md); this package has no wording of
// its own.

// ErrSpeakRefused means Speak did not start: the session is not running, the
// floor is not free, the request is empty, no voice is available, or
// governance denied it. Nothing was spoken and no report follows.
var ErrSpeakRefused = errors.New("voice: the agent cannot speak now")

// ErrSpeakDenied means governance refused the speech. It is reported wrapped
// in ErrSpeakRefused.
var ErrSpeakDenied = errors.New("voice: governance denied the speech")

// ErrNotInterruptible is the barge-in refusal while non-interruptible speech
// holds the floor.
var ErrNotInterruptible = errors.New("voice: the agent's speech is not interruptible")

// SpeakRequest is speech the agent starts itself.
type SpeakRequest struct {
	// ID identifies the speech, for example a prompt catalogue entry and its
	// version. It is the only part of the request that is ever reported.
	ID string

	// Text is what to say. Never logged, published or reported.
	Text string

	// Interruptible reports whether the caller may talk over it. False makes
	// a barge-in be refused while this speech holds the floor: the
	// announcement that is a caller's lawful basis must be heard in full
	// (INV-CV-2, I1). A hang-up or cancellation still ends it.
	Interruptible bool
}

// SpeakReport is how a speech ended.
type SpeakReport struct {
	// ID is the request's ID.
	ID string

	// Outcome is completed, interrupted, cancelled (the call ended under it),
	// failed or timeout.
	Outcome TurnOutcome

	// Reason is a declared reason code.
	Reason string

	// FramesSpoken is how many audio frames the media sink accepted.
	FramesSpoken uint64
}

// SpeakReportObserver is a PipelineObserver that also receives a report for
// every speech that started. Reports arrive on the speech's own goroutine.
//
// A speech is not a caller turn: it never reaches OnTurnComplete,
// OnResponseChunk or the completed-turns metric.
type SpeakReportObserver interface {
	PipelineObserver

	// OnSpeakReport reports how a speech ended.
	OnSpeakReport(r SpeakReport)
}

// Speak starts speech the agent initiates, and returns once it has started or
// been refused. How it ends arrives later as a SpeakReport.
//
// It may start only while the caller has not taken the floor: the session must
// be listening. A caller already mid-turn is never talked over by the agent's
// own initiative.
func (p *Pipeline) Speak(req SpeakRequest) error {
	if req.ID == "" || strings.TrimSpace(req.Text) == "" {
		return fmt.Errorf("%w: a speech needs an id and words", ErrSpeakRefused)
	}

	// Registered with the session's goroutines under the same lock stop uses
	// to mark the call ending, so a speech either starts while the session is
	// live or not at all.
	p.mu.Lock()
	if !p.started || p.ending.Load() || p.ctx.Err() != nil {
		p.mu.Unlock()
		return fmt.Errorf("%w: the session is not running", ErrSpeakRefused)
	}
	p.wg.Add(1)
	p.mu.Unlock()

	started := false
	defer func() {
		if !started {
			p.wg.Done()
		}
	}()

	voice, err := p.cfg.Registry.PickTTS(p.cfg.Language)
	if err != nil {
		return fmt.Errorf("%w: %w: synthesis: %s", ErrSpeakRefused, ErrProviderUnavailable, errText(err))
	}

	if denied := p.authoriseSpeech(); denied != nil {
		return denied
	}

	p.mu.Lock()
	p.speakSeq++
	seq := p.speakSeq
	p.mu.Unlock()

	generation, err := p.takeFloorToSpeak(seq, req.Interruptible)
	if err != nil {
		return err
	}

	turn := TurnID(fmt.Sprintf("%s-s%d", p.cfg.Session, seq))
	p.cfg.FSM.SetTurn(turn)

	started = true
	go p.speak(req, seq, turn, voice, generation)
	return nil
}

// authoriseSpeech asks governance, as every answer is asked.
func (p *Pipeline) authoriseSpeech() error {
	decision := p.cfg.Governor.Decide(governance.Request{
		Action: governance.Action{
			Kind:      governance.ActionConversation,
			Operation: "speak",
			Resource:  "voice.prompt",
			// Speech to a caller cannot be unsaid.
			Reversibility: governance.ReversibleNever,
			// Fixed text from the caller of Speak, not derived from the
			// caller's words.
			Classification: governance.ClassPublic,
		},
		Actor:    p.cfg.Actor,
		Subject:  p.cfg.Subject,
		Org:      p.cfg.Org,
		Business: p.cfg.Business,
		Session:  governance.SessionID(p.cfg.Session),
	})
	p.m.GovernanceDecisions.Inc(decision.Outcome.String())
	if decision.Outcome.Permits() {
		return nil
	}
	p.publish(VoiceEvent{
		Type:    EventGovernanceDenied,
		Session: p.cfg.Session, Call: p.cfg.Call,
		Reason: ReasonDenied,
		At:     p.clock.Now(),
	})
	return fmt.Errorf("%w: %w", ErrSpeakRefused, ErrSpeakDenied)
}

// takeFloorToSpeak moves the session from listening to synthesizing and reads
// the generation, in one step under the floor lock — as a turn does — and
// marks the floor unyielding for non-interruptible speech.
func (p *Pipeline) takeFloorToSpeak(seq uint64, interruptible bool) (uint64, error) {
	p.floor.Lock()
	defer p.floor.Unlock()

	// Asked first, so an ordinary "the floor is busy" is not recorded as an
	// invalid transition.
	if state := p.cfg.FSM.State(); state != StateListening {
		return 0, fmt.Errorf("%w: the floor is not free (%s)", ErrSpeakRefused, state)
	}
	if err := p.cfg.FSM.To(p.ctx, StateSynthesizing, ReasonOK); err != nil {
		// A caller's onset won the floor between the check and the move.
		return 0, fmt.Errorf("%w: %s", ErrSpeakRefused, errText(err))
	}
	if !interruptible {
		p.unyieldingSpeech = seq
	}
	return p.generation.Load(), nil
}

// releaseUnyielding ends a non-interruptible hold, if it is this speech's.
func (p *Pipeline) releaseUnyielding(seq uint64) {
	p.floor.Lock()
	defer p.floor.Unlock()
	if p.unyieldingSpeech == seq {
		p.unyieldingSpeech = 0
	}
}

// unyieldingHeld reports whether non-interruptible speech holds the floor.
func (p *Pipeline) unyieldingHeld() bool {
	p.floor.Lock()
	defer p.floor.Unlock()
	return p.unyieldingSpeech != 0
}

// speak runs one speech to its end, on its own goroutine.
func (p *Pipeline) speak(req SpeakRequest, seq uint64, turn TurnID, voice speech.TTSProvider, generation uint64) {
	defer p.wg.Done()
	// A backstop only: endSpeech releases the hold before it reports.
	defer p.releaseUnyielding(seq)

	ctx, cancel := context.WithTimeout(p.ctx, p.cfg.TurnTimeout)
	defer cancel()

	// A barge-in or a hang-up reaches this speech through here, as it reaches
	// a turn.
	p.mu.Lock()
	p.activeTurnCancel = cancel
	p.mu.Unlock()

	ttsStream, err := voice.OpenTTS(ctx, speech.TTSConfig{
		Session:  speech.SessionID(p.cfg.Session),
		Turn:     speech.TurnID(turn),
		Language: p.cfg.Language,
		Format:   p.cfg.Format,
		Prosody:  speech.DefaultProsody(),
	})
	if err != nil {
		end := answerEnd{outcome: OutcomeFailed, reason: ReasonStartFailed}
		switch {
		case timedOut(ctx):
			end = answerEnd{outcome: OutcomeTimeout, reason: ReasonTurnTimeout}
		case ctx.Err() == nil:
			p.m.ProviderFailures.Inc(string(voice.ID()), string(KindTTS), ReasonStartFailed)
			p.cfg.Registry.Report(ProviderID(voice.ID()), speech.OutcomeFailure)
			end.fault = fmt.Errorf("%w: opening synthesis: %s", ErrProviderUnavailable, errText(err))
		}
		p.endSpeech(req, seq, generation, end, 0)
		return
	}

	p.mu.Lock()
	p.activeTTS = ttsStream
	p.mu.Unlock()

	audioDone := make(chan struct{})
	var pumped pumpResult
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer close(audioDone)
		pumped = p.pumpAudio(ctx, turn, ttsStream, generation)
	}()

	submitted, refused := p.submitSpeech(req.Text, ttsStream)
	_ = ttsStream.CloseSend() //nolint:errcheck // the end of text; how the speech ended is read from its audio
	<-audioDone

	p.mu.Lock()
	if p.activeTTS == ttsStream {
		p.activeTTS = nil
	}
	p.mu.Unlock()

	p.endSpeech(req, seq, generation, speechOutcome(ctx, ttsStream, submitted, refused, pumped), pumped.delivered)
}

// submitSpeech hands the text to the voice a clause at a time. It returns how
// many clauses were taken and the first refusal that was not the stream being
// closed under it.
func (p *Pipeline) submitSpeech(text string, stream speech.TTSStream) (submitted int, refused error) {
	chunker, err := speech.NewChunker(p.cfg.Chunking)
	if err != nil {
		return 0, err
	}
	chunks := append(chunker.Push(text), chunker.Flush()...)
	for _, c := range chunks {
		err := stream.Synthesize(c)
		switch {
		case err == nil:
			submitted++
		case errors.Is(err, speech.ErrBackpressure):
			p.m.Backpressure.Inc(string(StageSynthesise))
			p.m.DroppedChunks.Inc(string(StageSynthesise), ReasonQueueFull)
		case errors.Is(err, speech.ErrSpeechSessionClosed):
			// Closed under it: a barge-in, the deadline or the call ending.
			return submitted, refused
		default:
			if refused == nil {
				refused = err
			}
		}
	}
	return submitted, refused
}

// speechOutcome decides how a speech ended, short of an interruption or the
// call ending: the deadline first, then whatever failed, then nothing heard.
func speechOutcome(
	ctx context.Context, stream speech.TTSStream, submitted int, refused error, pumped pumpResult,
) answerEnd {
	switch {
	case timedOut(ctx) && pumped.cut:
		return answerEnd{outcome: OutcomeTimeout, reason: ReasonTurnTimeout}
	case refused != nil:
		return answerEnd{
			outcome: OutcomeFailed, reason: faultReason(refused),
			fault: fmt.Errorf("%w: synthesising: %s", ErrProviderFailed, errText(refused)),
		}
	}
	if err := streamErr(stream); err != nil {
		return answerEnd{
			outcome: OutcomeFailed, reason: faultReason(err),
			fault: fmt.Errorf("%w: synthesis: %s", ErrProviderFailed, errText(err)),
		}
	}
	if pumped.err != nil {
		return answerEnd{outcome: OutcomeFailed, reason: faultReason(pumped.err)}
	}
	if pumped.delivered == 0 {
		if pumped.dropped > 0 {
			return answerEnd{outcome: OutcomeFailed, reason: ReasonQueueFull}
		}
		return answerEnd{
			outcome: OutcomeFailed, reason: ReasonInvalidOutput,
			fault: fmt.Errorf("%w: the speech produced no audio (%d clauses submitted)", ErrProviderFailed, submitted),
		}
	}
	return answerEnd{outcome: OutcomeCompleted, reason: ReasonOK}
}

// endSpeech hands the floor back and reports, once. The non-interruptible hold
// is released first, so whoever acts on the report finds the floor as it is.
func (p *Pipeline) endSpeech(req SpeakRequest, seq, generation uint64, end answerEnd, frames uint64) {
	p.releaseUnyielding(seq)
	r := SpeakReport{ID: req.ID, FramesSpoken: frames}
	switch interrupted, err := p.yieldSpeech(generation, end.reason); {
	case p.sessionEnding():
		r.Outcome, r.Reason = OutcomeCancelled, p.sessionEndReason()
	case interrupted:
		r.Outcome, r.Reason = OutcomeInterrupted, ReasonBargeIn
	default:
		// Recorded only now: a fault in speech the caller interrupted, or
		// the call ended under, is not one.
		p.note(end.fault)
		if err != nil {
			p.noteTransition(err)
		}
		r.Outcome, r.Reason = end.outcome, end.reason
	}
	if reporter, ok := p.observer.(SpeakReportObserver); ok {
		reporter.OnSpeakReport(r)
	}
}

// yieldSpeech returns the floor after a speech, unless an interruption or the
// call's end already moved the session on.
func (p *Pipeline) yieldSpeech(generation uint64, reason string) (interrupted bool, err error) {
	if p.sessionEnding() {
		return false, nil // stop makes the terminal transition
	}
	if reason == "" {
		reason = ReasonOK
	}
	return p.yieldFloor(generation, reason)
}
