package voice

import (
	"errors"
	"time"

	"github.com/callscreen/callscreen-platform/packages/go/conversation"
	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// ---------------------------------------------------------------------------
// Turn reports (G10)
// ---------------------------------------------------------------------------

// turnTrack is what one turn has done so far, for its report.
//
// Owned by the turn's goroutine: recognition and the rest of the turn run on it
// in sequence. The audio pump runs on its own goroutine and hands its count back
// in a pumpResult, read only after the pump has finished.
//
// A nil track is allowed and reports the outcome alone. Only the delegates that
// tests drive directly ([Pipeline.emptyTurn], [Pipeline.failSynthesis]) have
// none.
type turnTrack struct {
	report   TurnReport
	reported bool
}

func newTurnTrack(turn TurnID) *turnTrack {
	return &turnTrack{report: TurnReport{Turn: turn, Stage: StageRecognise}}
}

// reach records that the turn got as far as stage. Stages only move forward.
func (tr *turnTrack) reach(stage PipelineStage) {
	if tr != nil && stageOrder(stage) > stageOrder(tr.report.Stage) {
		tr.report.Stage = stage
	}
}

// transcribed records a usable final transcript.
func (tr *turnTrack) transcribed() {
	if tr != nil {
		tr.report.Transcribed = true
		tr.reach(StagePlan)
	}
}

// transcriptCut records that the caller's words were cut to their bound.
func (tr *turnTrack) transcriptCut(cut bool) {
	if tr != nil && cut {
		tr.report.TranscriptCut = true
	}
}

// recognitionCut records that the recognition deadline cut the caller off.
func (tr *turnTrack) recognitionCut() {
	if tr != nil {
		tr.report.RecognitionCut = true
	}
}

// planned records the engine's plan.
func (tr *turnTrack) planned(action conversation.Action) {
	if tr != nil {
		tr.report.Planned, tr.report.Action = true, action
	}
}

// spoke records what reached the caller and how far the answer got.
func (tr *turnTrack) spoke(submitted int, frames uint64) {
	if tr == nil {
		return
	}
	if submitted > 0 {
		tr.reach(StageSynthesise)
	}
	tr.report.FramesSpoken = frames
	if frames > 0 {
		tr.reach(StageAudioOut)
	}
}

// stageOrder is a stage's position in the flow.
func stageOrder(stage PipelineStage) int {
	for i, s := range AllPipelineStages() {
		if s == stage {
			return i
		}
	}
	return -1
}

// endTurn reports how a turn ended, exactly once. An empty stage keeps the
// furthest stage the turn reached.
//
// A cancelled turn — one the session's end cut short — goes to the report
// alone. It did not complete, so OnTurnComplete and the completed-turns metric
// never see it, as they never have.
func (p *Pipeline) endTurn(tr *turnTrack, outcome TurnOutcome, reason string, stage PipelineStage) {
	if tr != nil {
		if tr.reported {
			return
		}
		tr.reported = true
	}
	if outcome != OutcomeCancelled {
		p.m.TurnsCompleted.Inc(string(outcome))
		if p.observer != nil {
			p.observer.OnTurnComplete(outcome, reason)
		}
	}
	reporter, ok := p.observer.(TurnReportObserver)
	if tr == nil || !ok {
		return
	}
	r := tr.report
	r.Outcome, r.Reason = outcome, reason
	if stage != "" {
		r.Stage = stage
	}
	reporter.OnTurnReport(r)
}

// endCancelled reports a turn the session's end cut short.
func (p *Pipeline) endCancelled(tr *turnTrack) {
	p.endTurn(tr, OutcomeCancelled, p.sessionEndReason(), "")
}

// finishTurn reports a turn that left without reporting: one the session's end
// cut short, or one whose own transition the session refused while the call
// was live — an invariant violation noteTransition has already recorded.
func (p *Pipeline) finishTurn(tr *turnTrack) {
	if tr.reported {
		return
	}
	if p.sessionEnding() {
		p.endCancelled(tr)
		return
	}
	p.endTurn(tr, OutcomeFailed, ReasonCrashed, "")
}

// sessionEndReason is why the session is ending, in the declared vocabulary.
func (p *Pipeline) sessionEndReason() string {
	p.mu.Lock()
	reason := p.endReason
	p.mu.Unlock()
	switch {
	case reason == "":
		// Nothing called stop: the context Start was given ended.
		return ReasonRuntimeStopped
	case !validReason(reason):
		return ReasonCancelled
	default:
		return reason
	}
}

// streamErr returns the failure a provider's stream reports through the
// optional Err method, or nil.
//
// The speech stream ports report errors only from calls a caller makes. An
// engine that dies on its own has no such call to fail, so the whisper and
// piper adapters expose Err for the orchestrator to check once the stream has
// ended. Without it a dead recogniser is indistinguishable from a caller who
// said nothing, and a dead voice from an answer that simply ended.
func streamErr(stream any) error {
	if s, ok := stream.(interface{ Err() error }); ok {
		return s.Err()
	}
	return nil
}

// faultReason classifies a provider's failure into a declared reason.
func faultReason(err error) string {
	switch {
	case errors.Is(err, speech.ErrInvalidAudio):
		return ReasonInvalidOutput
	case errors.Is(err, speech.ErrProviderUnavailable), errors.Is(err, ErrProviderUnavailable),
		errors.Is(err, rt.ErrProviderUnavailable):
		return ReasonUnavailable
	default:
		return ReasonCrashed
	}
}

// pumpResult is what the audio pump did for its turn.
type pumpResult struct {
	// delivered is how many frames the media sink accepted.
	delivered uint64

	// firstFrameAt is when the media sink accepted the first of them.
	firstFrameAt time.Time

	// dropped is how many frames the media sink was too far behind to take.
	dropped uint64

	// cut reports that the pump left because the turn's context ended, with
	// audio possibly still to come.
	cut bool

	// err is a delivery failure that ended the pump, or nil.
	err error
}
