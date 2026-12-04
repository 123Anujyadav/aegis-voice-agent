package voicesession

import (
	"github.com/callscreen/callscreen-platform/packages/go/metrics"
)

// ---------------------------------------------------------------------------
// The session's measurements (VA-10c; docs/voice/OBSERVABILITY.md)
// ---------------------------------------------------------------------------
//
// The call-level complement to voice.VoiceMetrics. Every label value is a code
// declared in this package: no caller identity, no number, no words. A nil
// *Metrics records nothing.

// Kinds of turn charged to the fault budget.
const (
	FaultTurn                = "turn"                  // a planned turn that failed
	FaultTimeout             = "timeout"               // an answer the turn timeout cut short
	FaultLostTurn            = "lost_turn"             // an utterance whose plan never came
	FaultRecognitionNoResult = "recognition_no_result" // a recogniser that produced nothing by its deadline
)

// Metrics are the session's instruments.
type Metrics struct {
	CallsStarted     *metrics.Counter
	CallsEnded       *metrics.Counter // reason: one of the End* codes
	SilenceReprompts *metrics.Counter
	ChargedFaults    *metrics.Counter // kind: one of the Fault* codes
}

// NewMetrics registers the session's instruments on reg, so they are exposed
// beside the pipeline's (voice.VoiceMetrics.Registry); a nil reg gets a new
// registry.
func NewMetrics(reg *metrics.Registry) *Metrics {
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	return &Metrics{
		CallsStarted:     reg.Counter("voicesession_calls_started_total"),
		CallsEnded:       reg.Counter("voicesession_calls_ended_total", "reason"),
		SilenceReprompts: reg.Counter("voicesession_silence_reprompts_total"),
		ChargedFaults:    reg.Counter("voicesession_charged_faults_total", "kind"),
	}
}

func (m *Metrics) started() {
	if m != nil {
		m.CallsStarted.Inc()
	}
}

func (m *Metrics) ended(reason string) {
	if m != nil {
		m.CallsEnded.Inc(reason)
	}
}

func (m *Metrics) reprompted() {
	if m != nil {
		m.SilenceReprompts.Inc()
	}
}

func (m *Metrics) charged(kind string) {
	if m != nil {
		m.ChargedFaults.Inc(kind)
	}
}

// endReasons is every code CallsEnded may carry, for the vocabulary test.
func endReasons() []string {
	return []string{
		EndCallEnded, EndCancelled, EndCrashed, EndNoAnnouncement, EndAnnouncementFailed,
		EndInactivity, EndConversation, EndEscalated, EndTransferred, EndFaultBudget, EndPipelineStopped,
	}
}

// faultKinds is every code ChargedFaults may carry.
func faultKinds() []string {
	return []string{FaultTurn, FaultTimeout, FaultLostTurn, FaultRecognitionNoResult}
}
