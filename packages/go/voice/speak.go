package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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
	// (INV-CV-2, I1). A hang-up, cancellation or the turn timeout still ends
	// it. A caller whose onset was refused is not offered it again: speech
	// that runs on past the end of the announcement may go unrecognised.
	Interruptible bool

	// Response reports that the speech answers the caller's last utterance
	// (an apology, a clarification, the fault-end): its first frame ends that
	// turn's caller-perceived latency, as an answer's would (VA-10.1). Speech
	// the session starts on its own (the announcement, the opening, silence
	// prompts, a goodbye) is not a response.
	Response bool
}

// SpeakReport is how a speech ended.
type SpeakReport struct {
	// ID is the request's ID.
	ID string

	// Outcome is completed (every clause was synthesised and every frame
	// delivered), interrupted, cancelled (the call ended under it), failed or
	// timeout.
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
//
// The turn timeout bounds the whole speech, playback included: speech longer
// than TurnTimeout is cut off and reported as a timeout.
//
// Never call Speak from an EventPublisher or a state-change callback: the
// session publishes state changes synchronously while it holds the floor, and
// Speak takes the floor.
func (p *Pipeline) Speak(req SpeakRequest) error {
	_, err := p.SpeakTurn(req)
	return err
}

// SpeakTurn is Speak, also returning the turn the speech runs as: the Turn its
// state-change events carry. Read from the session afterwards it could already
// be a newer turn's, if the speech ended at once.
func (p *Pipeline) SpeakTurn(req SpeakRequest) (TurnID, error) {
	if req.ID == "" || strings.TrimSpace(req.Text) == "" {
		return "", fmt.Errorf("%w: a speech needs an id and words", ErrSpeakRefused)
	}
	chunks, err := p.clauses(req.Text)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrSpeakRefused, errText(err))
	}

	// Registered with the session's goroutines under the lock that marks the
	// session closing, so a speech either starts while the session is live or
	// not at all.
	p.mu.Lock()
	if !p.started || p.closing || p.ending.Load() || p.ctx.Err() != nil {
		p.mu.Unlock()
		return "", fmt.Errorf("%w: the session is not running", ErrSpeakRefused)
	}
	p.wg.Add(1)
	p.mu.Unlock()

	started := false
	defer func() {
		if !started {
			p.wg.Done()
		}
	}()

	// Asked before governance, so a decision is not spent on speech the
	// floor would refuse anyway. Asked again, authoritatively, under the floor.
	if state := p.cfg.FSM.State(); state != StateListening {
		return "", fmt.Errorf("%w: the floor is not free (%s)", ErrSpeakRefused, state)
	}

	voice, err := p.cfg.Registry.PickTTS(p.cfg.Language)
	if err != nil {
		return "", fmt.Errorf("%w: %w: synthesis: %s", ErrSpeakRefused, ErrProviderUnavailable, errText(err))
	}

	if denied := p.authoriseSpeech(); denied != nil {
		return "", denied
	}

	p.mu.Lock()
	p.speakSeq++
	seq := p.speakSeq
	p.mu.Unlock()
	turn := TurnID(fmt.Sprintf("%s-s%d", p.cfg.Session, seq))

	// The speech's context exists, and is reachable by a barge-in or a
	// hang-up, from the moment the speech holds the floor.
	ctx, cancel := context.WithTimeout(p.ctx, p.cfg.TurnTimeout)
	generation, err := p.takeFloorToSpeak(seq, turn, req.Interruptible, cancel)
	if err != nil {
		cancel()
		return "", err
	}

	started = true
	go p.speak(ctx, cancel, speechRun{
		req: req, seq: seq, turn: turn, chunks: chunks, generation: generation,
		started: p.clock.Now(), voice: voice.ID(),
	}, voice)
	return turn, nil
}

// clauses cuts the text into the clauses the voice is given.
func (p *Pipeline) clauses(text string) ([]speech.Chunk, error) {
	chunker, err := speech.NewChunker(p.cfg.Chunking)
	if err != nil {
		return nil, err
	}
	chunks := chunker.Push(text)
	chunks = append(chunks, chunker.Flush()...)
	if len(chunks) == 0 {
		return nil, errors.New("the text yields nothing to say")
	}
	return chunks, nil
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

// takeFloorToSpeak, in one step under the floor lock: checks the floor is free,
// names the turn, moves listening -> synthesizing, reads the generation, marks
// the floor unyielding for non-interruptible speech, and registers the
// speech's cancel where a barge-in or hang-up will find it.
func (p *Pipeline) takeFloorToSpeak(
	seq uint64, turn TurnID, interruptible bool, cancel context.CancelFunc,
) (uint64, error) {
	p.floor.Lock()
	defer p.floor.Unlock()

	// Asked first, so an ordinary "the floor is busy" is not recorded as an
	// invalid transition.
	if state := p.cfg.FSM.State(); state != StateListening {
		return 0, fmt.Errorf("%w: the floor is not free (%s)", ErrSpeakRefused, state)
	}
	p.cfg.FSM.SetTurn(turn)
	if err := p.cfg.FSM.To(p.ctx, StateSynthesizing, ReasonOK); err != nil {
		return 0, fmt.Errorf("%w: %s", ErrSpeakRefused, errText(err))
	}
	if !interruptible {
		p.unyieldingSpeech = seq
	}
	p.mu.Lock()
	p.activeTurnCancel = cancel
	p.mu.Unlock()
	return p.generation.Load(), nil
}

// releaseUnyielding ends a non-interruptible hold, if it is this speech's. A
// backstop: endSpeech releases it in the same step that hands the floor back.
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

// speechRun is one speech in flight.
type speechRun struct {
	req        SpeakRequest
	seq        uint64
	turn       TurnID
	chunks     []speech.Chunk
	generation uint64

	// started is when the speech took the floor, and voice the synthesiser
	// that speaks it: its first-frame latency (VA-10.1).
	started time.Time
	voice   speech.ProviderID
}

// speak runs one speech to its end, on its own goroutine.
func (p *Pipeline) speak(ctx context.Context, cancel context.CancelFunc, run speechRun, voice speech.TTSProvider) {
	defer p.wg.Done()
	defer cancel()
	defer p.releaseUnyielding(run.seq)

	ttsStream, err := voice.OpenTTS(ctx, speech.TTSConfig{
		Session:  speech.SessionID(p.cfg.Session),
		Turn:     speech.TurnID(run.turn),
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
		p.endSpeech(run, end, pumpResult{})
		return
	}

	// Registered only if the speech still holds the floor: a barge-in that
	// landed while the voice was opening must not find this stream where it
	// would close a newer turn's.
	if !p.registerSpeechStream(ttsStream, run.generation) {
		_ = ttsStream.Close() //nolint:errcheck // superseded before it spoke; closing only releases it
		p.endSpeech(run, answerEnd{outcome: OutcomeInterrupted, reason: ReasonBargeIn}, pumpResult{})
		return
	}

	if run.req.Response {
		p.expectResponse(run.turn, ResponsePrompt, "")
	}
	audioDone := make(chan struct{})
	var pumped pumpResult
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer close(audioDone)
		pumped = p.pumpAudio(ctx, run.turn, ttsStream, run.generation)
	}()

	refused := p.submitSpeech(ctx, run.chunks, ttsStream)
	_ = ttsStream.CloseSend() //nolint:errcheck // the end of text; how the speech ended is read from its audio
	<-audioDone

	p.mu.Lock()
	if p.activeTTS == ttsStream {
		p.activeTTS = nil
	}
	p.mu.Unlock()

	p.endSpeech(run, speechOutcome(ctx, ttsStream, refused, pumped), pumped)
}

// registerSpeechStream makes the speech's synthesis stream the one a barge-in
// abandons, if the speech still holds the floor.
func (p *Pipeline) registerSpeechStream(stream speech.TTSStream, generation uint64) bool {
	p.floor.Lock()
	defer p.floor.Unlock()
	if p.generation.Load() != generation {
		return false
	}
	p.mu.Lock()
	p.activeTTS = stream
	p.mu.Unlock()
	return true
}

// submitSpeech hands the text to the voice a clause at a time.
//
// A CLAUSE IS NEVER DROPPED. The text is fixed, and an announcement with a
// clause missing is not the announcement; a voice too busy to take a clause is
// offered it again until it does or the speech ends. It stops at the first
// refusal that is not backpressure, which it returns, or when the stream is
// closed under it (a barge-in, the deadline or the call ending).
func (p *Pipeline) submitSpeech(ctx context.Context, chunks []speech.Chunk, stream speech.TTSStream) error {
	for _, c := range chunks {
		for {
			err := stream.Synthesize(c)
			if err == nil {
				break
			}
			if !errors.Is(err, speech.ErrBackpressure) {
				if errors.Is(err, speech.ErrSpeechSessionClosed) || errors.Is(err, speech.ErrTTSCancelled) {
					return nil
				}
				return err
			}
			p.m.Backpressure.Inc(string(StageSynthesise))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(defaultSpeechBackpressureRetry):
			}
		}
	}
	return nil
}

// speechOutcome decides how a speech ended, short of an interruption or the
// call ending: the deadline first, then whatever failed, then anything the
// caller did not hear.
func speechOutcome(ctx context.Context, stream speech.TTSStream, refused error, pumped pumpResult) answerEnd {
	if timedOut(ctx) {
		return answerEnd{outcome: OutcomeTimeout, reason: ReasonTurnTimeout}
	}
	if refused != nil {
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
	switch {
	case pumped.err != nil:
		return answerEnd{outcome: OutcomeFailed, reason: faultReason(pumped.err)}
	case pumped.dropped > 0:
		// Media too far behind took only part of it: not heard in full, and
		// not the voice's fault.
		return answerEnd{outcome: OutcomeFailed, reason: ReasonQueueFull}
	case pumped.delivered == 0:
		return answerEnd{
			outcome: OutcomeFailed, reason: ReasonInvalidOutput,
			fault: fmt.Errorf("%w: the speech produced no audio", ErrProviderFailed),
		}
	}
	return answerEnd{outcome: OutcomeCompleted, reason: ReasonOK}
}

// endSpeech hands the floor back and reports, once.
func (p *Pipeline) endSpeech(run speechRun, end answerEnd, pumped pumpResult) {
	r := SpeakReport{ID: run.req.ID, FramesSpoken: pumped.delivered}
	switch interrupted, err := p.yieldSpeech(run, end.reason); {
	case p.sessionEnding():
		r.Outcome, r.Reason = OutcomeCancelled, p.sessionEndReason()
	case interrupted || end.outcome == OutcomeInterrupted:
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
	// The speech's first-frame latency, from taking the floor to the first
	// frame the media sink accepted, by how the speech ended (VA-10.1). A
	// speech that delivered no frame records nothing; only "completed" is a
	// speech heard in full.
	if first := pumped.firstFrameAt; !first.IsZero() && !first.Before(run.started) {
		p.m.SpeechFirstAudio.Observe(first.Sub(run.started).Seconds(), string(run.voice), string(r.Outcome))
	}
	if reporter, ok := p.observer.(SpeakReportObserver); ok {
		reporter.OnSpeakReport(r)
	}
}

// yieldSpeech returns the floor after a speech, in one step under the floor
// lock: the non-interruptible hold ends, and the session returns to listening
// — unless an interruption or the call's end already moved it on. One step,
// so no barge-in can land between the hold ending and the floor returning.
func (p *Pipeline) yieldSpeech(run speechRun, reason string) (interrupted bool, err error) {
	p.floor.Lock()
	defer p.floor.Unlock()
	if p.unyieldingSpeech == run.seq {
		p.unyieldingSpeech = 0
	}
	if p.sessionEnding() {
		return false, nil // stop makes the terminal transition
	}
	if p.generation.Load() != run.generation {
		return true, nil
	}
	if reason == "" {
		reason = ReasonOK
	}
	return false, p.cfg.FSM.To(p.ctx, StateListening, reason)
}
