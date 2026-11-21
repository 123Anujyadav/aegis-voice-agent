// Package voicesession is the voice session orchestrator (VA-5b): one actor per
// call, between telephony, the voice pipeline and the conversation engine.
//
// # What it owns
//
//   - The call's lifecycle, from answer to cleanup.
//   - Every event the conversation engine receives. The engine's Handle takes
//     no lock, so one goroutine — the session's actor — is its only caller.
//   - What the agent says when the caller did not ask: the announcement, and
//     prompts. Only APPROVED wording, through a PromptLibrary. This package
//     contains no wording, and a prompt that has not been approved is silence.
//   - The call's bounded, in-memory context window (window.go).
//
// # What it does not own
//
// Acoustic judgement (audio intelligence), dialogue decisions (the engine),
// authorisation (governance), the floor and stale-audio guards (the pipeline),
// and telephony (a CallLeg port, not implemented here).
//
// # Privacy
//
// Nothing here logs, stores, publishes or reports the caller's words, the
// agent's answers or a prompt's text. The Summary a session returns carries
// codes and counts only.
package voicesession

import (
	"github.com/callscreen/callscreen-platform/packages/go/media"
	"github.com/callscreen/callscreen-platform/packages/go/voice"
)

// CallLeg is the telephony side of one call. Implemented by a telephony adapter
// that does not exist yet; faked in tests.
type CallLeg interface {
	// Answered is closed when the carrier has connected the caller.
	Answered() <-chan struct{}

	// HungUp is closed when the caller or the carrier ends the leg.
	HungUp() <-chan struct{}

	// Frames is the caller's audio. Closed when the leg closes.
	Frames() <-chan media.Frame

	// Output receives the agent's audio.
	Output() voice.FrameSink

	// Release hangs up this side. Idempotent.
	Release() error
}

// PromptKind names a situation in which the agent speaks on its own initiative.
// The kinds follow docs/voice/G4-G5-CALLER-WORDING-PROPOSAL.md; the wording for
// each is an owner decision.
type PromptKind string

// The prompt kinds.
const (
	// PromptAnnouncement is the caller's lawful basis (I1). REQUIRED: without
	// an approved announcement the call is not screened at all.
	PromptAnnouncement PromptKind = "announcement"

	// PromptOpening is the agent's first question, after the announcement.
	PromptOpening PromptKind = "opening"

	// PromptSilence is said when the caller has been silent; attempt counts
	// from 1.
	PromptSilence PromptKind = "silence"

	// PromptSilenceEnd is said before the call ends for silence.
	PromptSilenceEnd PromptKind = "silence_end"

	// PromptClarifyNoise asks the caller to repeat: only for a clarification
	// that sets no expectation.
	PromptClarifyNoise PromptKind = "clarify_noise"

	// PromptApology follows a turn that failed or timed out.
	PromptApology PromptKind = "apology"

	// PromptGoodbye is said when the conversation ends on the agent's side.
	PromptGoodbye PromptKind = "goodbye"

	// PromptFaultEnd is said when repeated faults end the call.
	PromptFaultEnd PromptKind = "fault_end"
)

// Prompt is approved wording.
type Prompt struct {
	// ID identifies the wording and its version. The only part ever
	// reported.
	ID string

	// Text is the words. Never logged, stored or reported.
	Text string
}

// PromptLibrary returns APPROVED wording only. A kind with no approved wording
// returns false, and the session says nothing in its place.
type PromptLibrary interface {
	Prompt(kind PromptKind, attempt int) (Prompt, bool)
}

// noPrompts is the library with nothing approved: the state of the product
// until the owner approves wording.
type noPrompts struct{}

// Prompt approves nothing.
func (noPrompts) Prompt(PromptKind, int) (Prompt, bool) { return Prompt{}, false }
