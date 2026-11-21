package voice

import (
	"math"

	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
)

// The recogniser's confidence, as the conversation engine receives it (G1).
//
// Before this, the pipeline handed the conversation engine an Utterance with
// no ASRConfidence at all, so every utterance arrived with confidence 0. The
// engine's first check (conversation.IntentEngine.Resolve, "noise first")
// treats anything below MinASRConfidence (0.40 by default) as noise and plans a
// clarification, and this pipeline speaks only a "respond" plan: a caller who
// said something perfectly clear was never answered.
//
// THE MAPPING, AND WHY.
//
// A segment's Confidence (speech.TranscriptSegment) is 0..1, or
// speech.ConfidenceUnknown (-1) for a recogniser that reports none. The
// engine's ASRConfidence (conversation.Utterance) is 0..1 and has no
// "unknown". The two are mapped so that a genuine zero and an absent value stay
// different:
//
//   - A reported confidence in 0..1 is passed through unchanged. A genuine 0
//     (or anything under the engine's threshold) is still noise, exactly as
//     the engine's contract intends.
//   - ConfidenceUnknown becomes confidenceUnknownToEngine (1.0): the engine's
//     noise gate is NOT applied, because it is a judgement about evidence the
//     recogniser did not give. It is not a claim that the words are right.
//     Both local recognisers (whispercli, whispercpp) always report
//     ConfidenceUnknown, so mapping it to noise would mean they could never
//     produce an answer.
//
// WHAT STILL STANDS BETWEEN AN UNKNOWN-CONFIDENCE UTTERANCE AND A RESPONSE, AND
// WHAT DOES NOT (independent review of G1). Usually classification decides,
// with its accept, reject and ambiguity thresholds. Two engine paths have no
// threshold and are therefore no longer filtered by the noise gate for
// unknown confidence:
//   - the fallback intent: when the classifier recognises nothing, the
//     default configuration accepts IntentFallback and the planner responds;
//   - a yes/no expectation: any utterance containing a yes/no word is taken
//     as an answer at full confidence.
//
// And a turn is not proof of clear speech: audio intelligence can force an
// endpoint at its maximum turn length on a noisy line, and a recogniser can
// hallucinate a short word from noise. Before G1 nothing was answered at all;
// the residual risk (a confirmation or a fallback reply from noise) is
// recorded for the owner. Mitigations not taken here: passing Truncated for a
// forced endpoint, or deriving a confidence from the recogniser's own
// no-speech or log-probability output.
//   - A value outside the contract (outside 0..1 and not ConfidenceUnknown, or
//     NaN) becomes 0: an unusable report is not evidence of clear speech, and
//     the engine treats the utterance as noise and asks again.
//
// The conversation module is frozen, so it cannot gain an explicit "unknown";
// if it ever does, this mapping should pass that through instead.
const confidenceUnknownToEngine = 1.0

// asrConfidence maps a final segment's confidence onto
// conversation.Utterance.ASRConfidence, as documented above.
func asrConfidence(c float64) float64 {
	switch {
	case c == speech.ConfidenceUnknown:
		return confidenceUnknownToEngine
	case math.IsNaN(c), c < 0, c > 1:
		return 0
	default:
		return c
	}
}
