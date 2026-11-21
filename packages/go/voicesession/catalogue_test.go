package voicesession

import "testing"

// The owner-approved wording, 2026-11-21, verbatim. Changing a sentence here
// without a new approval is exactly what this test exists to catch.
func TestCatalogue_HoldsExactlyTheApprovedWording(t *testing.T) {
	t.Parallel()
	want := []struct {
		kind    PromptKind
		attempt int
		id      string
		text    string
	}{
		{PromptOpening, 1, "OPEN-1.v1", "May I ask who's calling, and why?"},
		{PromptSilence, 1, "SIL-1.v1", "Sorry, I didn't hear anything. Please go ahead."},
		{PromptSilence, 2, "SIL-2.v1", "I still can't hear you. If you're there, please say who's calling."},
		{PromptSilenceEnd, 1, "SIL-END.v1", "I'm going to end this call now. Goodbye."},
		{PromptClarifyNoise, 1, "CL-NOISE.v1", "Sorry, I didn't catch that. Could you say it again?"},
		{PromptApology, 1, "AP-1.v1", "Sorry, I had a problem there. Could you say that again?"},
		{PromptFaultEnd, 1, "AP-END.v1", "Sorry, I'm not able to continue this call right now. Please try again later. Goodbye."},
		{PromptGoodbye, 1, "END-1.v1", "Thank you for calling. Goodbye."},
	}
	lib := ApprovedCatalogue()
	for _, w := range want {
		p, ok := lib.Prompt(w.kind, w.attempt)
		if !ok || p.ID != w.id || p.Text != w.text {
			t.Errorf("%s attempt %d: got %q %q (%v), want %q %q", w.kind, w.attempt, p.ID, p.Text, ok, w.id, w.text)
		}
	}
	if n := len(approvedEntries()); n != len(want) {
		t.Errorf("the catalogue holds %d entries; %d were approved", n, len(want))
	}
}

// No announcement is approved (legal review pending; "recorded" barred), so the
// catalogue has none, and a call using it alone is not screened.
func TestCatalogue_HasNoAnnouncement(t *testing.T) {
	t.Parallel()
	if p, ok := ApprovedCatalogue().Prompt(PromptAnnouncement, 1); ok {
		t.Fatalf("the approved catalogue holds an announcement (%s): none is approved", p.ID)
	}
	for _, e := range approvedEntries() {
		if containsFold(e.prompt.Text, "record") {
			t.Errorf("%s mentions recording: nothing records, and that claim is barred", e.prompt.ID)
		}
	}
}

// Only two silence prompts were approved: a third reprompt is silent.
func TestCatalogue_SilenceBeyondTheApprovedTwoIsSilent(t *testing.T) {
	t.Parallel()
	if p, ok := ApprovedCatalogue().Prompt(PromptSilence, 3); ok {
		t.Fatalf("a third silence prompt exists (%s); only two were approved", p.ID)
	}
}

// The approved catalogue alone screens no call.
func TestCatalogue_AloneItScreensNoCall(t *testing.T) {
	t.Parallel()
	c := newCall(t, callOpts{prompts: ApprovedCatalogue(), carrier: true})
	c.run(t.Context(), t)
	c.carrier.answer()
	sum := c.ended(t)
	if sum.EndReason != EndNoAnnouncement || len(sum.Spoken) != 0 || c.carrier.out.heard.Load() != 0 {
		t.Fatalf("summary %+v, %d frames heard: want no screening and nothing said", sum, c.carrier.out.heard.Load())
	}
}

func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if a|0x20 != b|0x20 {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
