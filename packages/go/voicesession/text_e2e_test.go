package voicesession

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// VA-9, owner decision D5: every text limit counts Unicode code points, with
// the approved numbers (1,000 per side, 4,000 in all). End to end, in Hindi,
// English and mixed text. Every string is a test placeholder.
// ---------------------------------------------------------------------------

func TestText_EveryLimitCountsCharactersNotBytes(t *testing.T) {
	t.Parallel()
	hindi := strings.TrimSpace(strings.Repeat("मैं अपना बैलेंस जानना चाहता हूँ ", 22)) // ~700 code points, ~2,000 bytes
	for _, c := range []struct {
		name string
		said string
		cut  bool
	}{
		{"hindi within 1,000 characters but over 1,000 bytes is whole", hindi, false},
		{"hindi over 1,000 characters is cut on a whole character", hindi + " " + hindi, true},
		{"english within the limit is whole", strings.Repeat("placeholder ", 80), false},
		{"mixed within the limit is whole", strings.Repeat("मेरा नाम राज है and I am calling about my loan ", 15), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			said := strings.TrimSpace(c.said)
			call := e2eCall(t, callOpts{stt: []heard{{text: said, conf: 0.9}}})
			call.callerSays(t)
			waitFor(t, "the exchange to be kept", func() bool { return len(call.s.historyMessages()) == 2 })
			call.settled(t)

			msgs := call.gen.asked()[0].Messages
			got := msgs[len(msgs)-1].Content
			kept := call.s.historyMessages()[0].Content
			n := utf8.RuneCountInString(got)
			switch {
			case n > 1000:
				t.Errorf("the model got %d characters, over the 1,000 limit", n)
			case !strings.HasPrefix(said, got):
				t.Error("the model's text is not a prefix of what was said: words were added or changed")
			case c.cut && got == said:
				t.Error("an utterance over 1,000 characters was not cut")
			case !c.cut && got != said:
				t.Errorf("an utterance of %d characters (%d bytes) was cut to %d", utf8.RuneCountInString(said), len(said), n)
			case kept != got:
				t.Error("the context window kept a different text from the one the model got")
			}
			call.carrier.hangUp()
			sum := call.ended(t)
			if (sum.TranscriptCuts == 1) != c.cut {
				t.Errorf("summary %+v, want TranscriptCuts %v", sum, c.cut)
			}
			afterTheCall(t, call)
		})
	}
}
