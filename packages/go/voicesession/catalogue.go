package voicesession

// ---------------------------------------------------------------------------
// The approved prompt catalogue (VA-6)
// ---------------------------------------------------------------------------
//
// OWNER-APPROVED WORDING, 2026-11-21 (docs/voice/PROMPT-CATALOGUE.md): eight
// prompts, verbatim. A change of wording is a new version and a new approval;
// TestCatalogue_HoldsExactlyTheApprovedWording pins every sentence.
//
// THERE IS NO ANNOUNCEMENT HERE. The announcement candidate (ANN-P) awaits
// qualified legal review, and the "recorded" wording (ANN-R) is barred
// (docs/voice/ANNOUNCEMENT-DECISION.md). A session given only this catalogue
// therefore screens no call: with no approved announcement it ends before
// anything starts (EndNoAnnouncement). That is deliberate.

// catalogueKey selects an entry: a kind, and for silence the attempt number.
type catalogueKey struct {
	kind    PromptKind
	attempt int // 0: any attempt
}

// approved is the catalogue, by kind and attempt.
var approved = map[catalogueKey]Prompt{
	{PromptOpening, 0}:      {ID: "OPEN-1.v1", Text: "May I ask who's calling, and why?"},
	{PromptSilence, 1}:      {ID: "SIL-1.v1", Text: "Sorry, I didn't hear anything. Please go ahead."},
	{PromptSilence, 2}:      {ID: "SIL-2.v1", Text: "I still can't hear you. If you're there, please say who's calling."},
	{PromptSilenceEnd, 0}:   {ID: "SIL-END.v1", Text: "I'm going to end this call now. Goodbye."},
	{PromptClarifyNoise, 0}: {ID: "CL-NOISE.v1", Text: "Sorry, I didn't catch that. Could you say it again?"},
	{PromptApology, 0}:      {ID: "AP-1.v1", Text: "Sorry, I had a problem there. Could you say that again?"},
	{PromptFaultEnd, 0}: {
		ID:   "AP-END.v1",
		Text: "Sorry, I'm not able to continue this call right now. Please try again later. Goodbye.",
	},
	{PromptGoodbye, 0}: {ID: "END-1.v1", Text: "Thank you for calling. Goodbye."},
}

// approvedCatalogue is the PromptLibrary over the approved wording.
type approvedCatalogue struct{}

// ApprovedCatalogue returns the owner-approved prompts. It holds no
// announcement (see the file comment).
func ApprovedCatalogue() PromptLibrary { return approvedCatalogue{} }

// Prompt returns the approved wording for a kind, or false. Silence prompts
// exist for attempts 1 and 2 only; a policy with more reprompts is silent for
// the rest.
func (approvedCatalogue) Prompt(kind PromptKind, attempt int) (Prompt, bool) {
	if p, ok := approved[catalogueKey{kind, attempt}]; ok {
		return p, true
	}
	p, ok := approved[catalogueKey{kind, 0}]
	return p, ok
}
