package voice

import (
	"fmt"
	"time"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// The recognition deadline (VA-9; docs/voice/RECOGNITION-DEADLINE-DESIGN.md)
// ---------------------------------------------------------------------------
//
// Without it, nothing bounds a caller turn between its onset and the
// recogniser's final: the turn timeout starts only at planning, and the
// session's silence timer is off while the caller holds the floor. A
// recogniser that never finishes, or audio the endpoint never ends, held the
// turn — and the caller in silence — until the call ended.
//
// One deadline per turn, in two steps, both on the pipeline clock:
//
//  1. At MaxUtteranceDuration the caller's audio ends: the stream stops being
//     the pipeline's open recogniser, so no further frame reaches it, and
//     CloseSend asks it to finalise.
//  2. It then has RecognitionFinalGrace to close its results. If it does not,
//     its stream is closed and never read again.

// recognitionDeadline is one turn's deadline. Owned by the turn goroutine.
type recognitionDeadline struct {
	p      *Pipeline
	stream speech.STTStream
	turn   TurnID

	limitTimer, graceTimer rt.Timer

	// opened is when the recogniser opened: where the turn's recognition, and
	// its deadline, are measured from.
	opened time.Time

	// cut is set when the deadline ended the caller's audio.
	cut bool
}

func newRecognitionDeadline(p *Pipeline, stream speech.STTStream, turn TurnID) *recognitionDeadline {
	d := &recognitionDeadline{p: p, stream: stream, turn: turn, opened: p.clock.Now()}
	if p.cfg.MaxUtteranceDuration > 0 {
		d.limitTimer = p.clock.NewTimer(p.cfg.MaxUtteranceDuration)
	}
	return d
}

// deadline fires when the caller's turn has lasted MaxUtteranceDuration. Nil
// (never ready) when there is no deadline, or once it has fired.
func (d *recognitionDeadline) deadline() <-chan time.Time {
	if d.limitTimer == nil || d.cut {
		return nil
	}
	return d.limitTimer.C()
}

// grace fires when the recogniser has had its grace to finalise. Nil until
// the deadline has fired.
func (d *recognitionDeadline) grace() <-chan time.Time {
	if d.graceTimer == nil {
		return nil
	}
	return d.graceTimer.C()
}

// endAudio ends the caller's audio for this turn, first, and starts the
// grace.
func (d *recognitionDeadline) endAudio() {
	d.cut = true
	p := d.p
	// The caller's speech ends here, for what they wait through, unless the
	// endpoint ended it first (latency.go).
	p.markEndOfSpeech(d.turn)

	// Audio input stops before anything else: from here onFrame finds no open
	// recogniser and sends this one nothing more. The turn stays transcribing,
	// so the caller still talking opens no new turn until this one ends.
	p.mu.Lock()
	if p.sttOpen == d.stream {
		p.sttOpen = nil
	}
	p.mu.Unlock()

	// The grace starts before the recogniser is told: whoever sees the end of
	// audio knows the grace is running.
	grace := p.cfg.RecognitionFinalGrace
	if grace == 0 {
		grace = defaultRecognitionFinalGrace
	}
	d.graceTimer = p.clock.NewTimer(grace)
	_ = d.stream.CloseSend() //nolint:errcheck // an end-of-audio signal; the outcome is read from the results
}

func (d *recognitionDeadline) stop() {
	if d.limitTimer != nil {
		d.limitTimer.Stop()
	}
	if d.graceTimer != nil {
		d.graceTimer.Stop()
	}
}

// recognitionExpired ends a turn the deadline reached without a final (D3).
//
// The caller's words never reach the engine. A recogniser that produced
// segments was working and is not a failure; one that produced nothing at all
// in the whole turn is, and its health pays for it so the router can move to
// another. A hang-up meanwhile is only the hang-up.
//
// The took argument is how long the recognition lasted. It is recorded before
// the turn is reported, as on every other path, so a reader of the report
// finds it there.
func (p *Pipeline) recognitionExpired(tr *turnTrack, provider speech.ProviderID, heard bool, took float64) {
	p.closeRecognition()
	if p.sessionEnding() {
		p.m.RecognitionSeconds.Observe(took, ReasonCancelled) // the call ended in the grace
		p.endCancelled(tr)
		return
	}
	reason := ReasonRecognitionTimeout
	if !heard {
		reason = ReasonRecognitionNoResult
		p.note(fmt.Errorf("%w: recognition produced nothing by its deadline", ErrProviderFailed))
		p.m.ProviderFailures.Inc(string(provider), string(KindSTT), ReasonRecognitionNoResult)
		p.cfg.Registry.Report(ProviderID(provider), speech.OutcomeFailure)
	}
	p.m.RecognitionDeadlines.Inc(reason)
	p.m.RecognitionSeconds.Observe(took, reason)
	if err := p.cfg.FSM.To(p.ctx, StateListening, reason); err != nil {
		p.noteTransition(err)
	}
	p.endTurn(tr, OutcomeTimeout, reason, StageRecognise)
}
