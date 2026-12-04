package voice

import "time"

// ---------------------------------------------------------------------------
// Caller-perceived response latency (VA-10.1; docs/voice/OBSERVABILITY.md)
// ---------------------------------------------------------------------------
//
// From the end of the caller's speech to the first frame of the response the
// media sink accepted: what the caller waits through, in this process.
//
//   - START: the turn's end of speech. Phase 11D confirming the endpoint, or —
//     for a caller still talking — the recognition deadline ending their
//     audio. A turn whose recogniser finished before either has no start, and
//     nothing is recorded for it.
//   - END: the first frame of the response that answers that turn: the
//     model's answer for that turn ("answer"), or session speech marked as a
//     response to the caller (SpeakRequest.Response: the apology, the noise
//     clarification, the fault-end; "prompt").
//
// One start is consumed by one end, at most: it is cleared when a response
// uses it and when the next turn opens, so a stale start can never measure a
// later response. A response that delivers no frame (failed, cancelled, hung
// up, empty) records nothing. The state is read and written under p.mu; the
// observation itself is made after releasing it.

// Response kinds, the response_latency label.
const (
	ResponseAnswer = "answer"
	ResponsePrompt = "prompt"
)

// endOfSpeech is the last caller turn's end of speech, until a response uses
// it or the next turn opens.
type endOfSpeech struct {
	turn TurnID
	at   time.Time
	set  bool
}

// responder is a pump whose first frame may end the latency.
type responder struct {
	kind string
	// turn is the caller turn an answer responds to; empty for session
	// speech, which responds to whichever turn last ended.
	turn TurnID
}

// markEndOfSpeech records turn's end of speech, if it has none yet: the first
// boundary (the endpoint, or the deadline) is the one the caller lived. A
// mark for a turn that is no longer the latest (a late endpoint racing the
// next turn's opening) is dropped: it could only be stale.
func (p *Pipeline) markEndOfSpeech(turn TurnID) {
	if turn == "" {
		return
	}
	now := p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if turn != p.lastTurn || (p.eos.set && p.eos.turn == turn) {
		return
	}
	p.eos = endOfSpeech{turn: turn, at: now, set: true}
}

// expectResponse registers the pump about to run under pumpTurn as a
// response of the given kind.
func (p *Pipeline) expectResponse(pumpTurn TurnID, kind string, callerTurn TurnID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.responders == nil {
		p.responders = make(map[TurnID]responder)
	}
	p.responders[pumpTurn] = responder{kind: kind, turn: callerTurn}
}

// forgetResponder drops a pump's registration, delivered or not.
func (p *Pipeline) forgetResponder(pumpTurn TurnID) {
	p.mu.Lock()
	delete(p.responders, pumpTurn)
	p.mu.Unlock()
}

// firstResponseFrame is a pump's first delivered frame, at at: if the pump is a
// response and an end of speech is waiting for it, the latency is recorded and
// the end of speech consumed.
func (p *Pipeline) firstResponseFrame(pumpTurn TurnID, at time.Time) {
	p.mu.Lock()
	r, ok := p.responders[pumpTurn]
	delete(p.responders, pumpTurn)
	eos := p.eos
	use := ok && eos.set && (r.turn == "" || r.turn == eos.turn) && !at.Before(eos.at)
	if use {
		p.eos = endOfSpeech{}
	}
	p.mu.Unlock()
	if use {
		p.m.ResponseLatency.Observe(at.Sub(eos.at).Seconds(), r.kind)
	}
}

// ---------------------------------------------------------------------------
// Recognition latency (VA-10.2)
// ---------------------------------------------------------------------------
//
// From the same end of speech to the arrival of the final transcript the turn
// uses: the recogniser's share of the caller's wait, where the response
// latency above is all of it. Recorded once per turn that recognised a final
// (reason ok, or recognition_cut for a caller the deadline cut off), when the
// turn takes its final; read without consuming the end of speech, which the
// response still needs. Nothing is recorded with no end of speech, with no
// final (a timeout, a failure, a hang-up), or for a final that arrived at or
// before the end of speech (no positive duration exists).

// observeRecognitionLatency records turn's recognition latency, if it has one.
func (p *Pipeline) observeRecognitionLatency(turn TurnID, finalAt time.Time, reason string) {
	p.mu.Lock()
	eos := p.eos
	p.mu.Unlock()
	if !eos.set || eos.turn != turn || finalAt.IsZero() || !finalAt.After(eos.at) {
		return
	}
	p.m.RecognitionLatency.Observe(finalAt.Sub(eos.at).Seconds(), reason)
}

// allResponseKinds is every response_latency label value, for the vocabulary
// test.
func allResponseKinds() []string { return []string{ResponseAnswer, ResponsePrompt} }
