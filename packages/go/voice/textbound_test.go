package voice

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// VA-8 §3: text bounds in Hindi, English, mixed text and with Indic joiners.
// Every string is a test placeholder.
// ---------------------------------------------------------------------------

// The joiners, by code point: invisible in source, so never written literally.
const (
	zwj  = string(rune(zeroWidthJoiner))
	zwnj = string(rune(zeroWidthNonJoiner))
)

func TestClipText_KeepsEveryCharacterWhole(t *testing.T) {
	t.Parallel()
	namaste := "नमस्ते" // न म स ् त े: three bytes each, eighteen in all
	for _, c := range []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"english fits", "hello world", 11, "hello world"},
		{"english cut", "hello world", 7, "hello w"},
		{"nothing allowed", "hello", 0, ""},
		{"accent kept with its letter", "cafe" + string(rune(0x0301)) + "s", 5, "caf"},

		// The conjunct स्ते is one character: a cut anywhere inside it drops it whole.
		{"hindi before the first letter ends", namaste, 2, ""},
		{"hindi one letter", namaste, 5, "न"},
		{"hindi not before the virama", namaste, 9, "नम"},
		{"hindi not after the virama", namaste, 12, "नम"},
		{"hindi not before the vowel sign", namaste, 15, "नम"},
		{"hindi whole", namaste, 18, namaste},
		{"a vowel sign stays on its consonant", "कि", 3, ""},
		{"bengali conjunct", "ক্ষ", 6, ""},

		// A word that ends in a virama ends there (GB9c joins only a following
		// consonant): the cut keeps it whole (VA-8 review M1).
		{"hindi word ending in a virama", "जगत् है", len("जगत्"), "जगत्"},
		{"hindi word ending in a virama, then a space", "जगत् है", len("जगत् "), "जगत् "},
		{"tamil words end in the pulli", "நான் என்", len("நான்"), "நான்"},
		{"tamil after the first word", "நான் என்", len("நான் "), "நான் "},
		// Tamil's pulli does not join a conjunct in Unicode: its words split there.
		{"tamil pulli does not link", "க்ஷ", len("க்"), "க்"},

		// A zero-width joiner joins the half-form to the next consonant.
		{"not after a joiner", "a क्" + zwj + "ष", 11, "a "},
		{"not before a joiner", "a क्" + zwj + "ष", 8, "a "},
		{"the joined pair whole", "a क्" + zwj + "ष", 14, "a क्" + zwj + "ष"},
		// A non-joiner ends the half-form: the cluster ends after it.
		{"after a non-joiner", "र्" + zwnj + "य", 9, "र्" + zwnj},
		{"not before a non-joiner", "र्" + zwnj + "य", 6, ""},

		{"mixed, cut inside a hindi word", "Call me at नौ बजे", 14, "Call me at "},
		{"mixed, cut after a hindi word", "Call me at नौ बजे", 17, "Call me at नौ"},
		{"mixed, cut inside the next hindi word", "Call me at नौ बजे", 24, "Call me at नौ ब"},
		{"emoji modifier kept with its emoji", "ok 👍🏽", 7, "ok "},
	} {
		if got := ClipText(c.in, c.max); got != c.want {
			t.Errorf("%s: ClipText(%q, %d) = %q, want %q", c.name, c.in, c.max, got, c.want)
		}
	}
}

// For every bound, the cut is a prefix within the bound, valid UTF-8, and
// never inside a character.
func TestClipText_PropertiesAtEveryBound(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"I would like to check my balance please",
		"मैं अपना बैलेंस जानना चाहता हूँ",
		"मेरा नाम राज है and I am calling about my क्" + zwj + "षमा request",
		"আমি আমার ব্যালেন্স জানতে চাই",
		"நான் என் இருப்பை அறிய விரும்புகிறேன்",
		"ok 👍🏽 नमस्ते",
	} {
		for n := 0; n <= len(s)+1; n++ {
			got := ClipText(s, n)
			switch {
			case !strings.HasPrefix(s, got):
				t.Fatalf("ClipText(%q, %d) = %q is not a prefix", s, n, got)
			case len(got) > n:
				t.Fatalf("ClipText(%q, %d) = %q is %d bytes", s, n, got, len(got))
			case !utf8.ValidString(got):
				t.Fatalf("ClipText(%q, %d) = %q is not valid UTF-8", s, n, got)
			case got != "" && got != s && !clusterBoundary(s, len(got)):
				t.Fatalf("ClipText(%q, %d) = %q ends inside a character", s, n, got)
			}
		}
	}
}

// A Hindi transcript over its bound reaches the engine and the model cut on a
// whole character, with its joiners intact.
func TestSafety_AHindiTranscriptIsCutOnAWholeCharacter(t *testing.T) {
	t.Parallel()
	said := strings.Repeat("नमस्ते क्"+zwj+"षमा ", 10)
	for _, bound := range []int{50, 51, 52, 53, 60, 61} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			t.Parallel()
			r := newSafetyRig(t, harnessOpts{segments: finalSaying(said)},
				func(c *PipelineConfig) { c.MaxTranscriptChars = bound })
			r.turn(t)
			r.planner.mu.Lock()
			text := r.planner.events[0].Utterance.Text
			r.planner.mu.Unlock()
			if len(text) > bound || !strings.HasPrefix(said, text) || !clusterBoundary(said, len(text)) {
				t.Errorf("the engine got %q (%d bytes) for a bound of %d", text, len(text), bound)
			}
			if !strings.Contains(text, zwj) && len(text) > len("नमस्ते क्"+zwj+"षमा") {
				t.Error("the joiner was removed from the caller's words")
			}
		})
	}
}

// An answer that ends exactly at the bound, then only a space, is not cut —
// in Hindi too, where the last word ends in a virama (VA-8 review M1).
func TestSafety_AHindiAnswerEndingAtTheBoundIsNotCut(t *testing.T) {
	t.Parallel()
	s := &synthesisSink{limit: len("नमस्ते जगत्"), overLimit: make(chan struct{})}
	text, full, _ := s.admit("नमस्ते जगत् ")
	if full || text != "नमस्ते जगत् " {
		t.Errorf("admit = %q, bounded %v; want the whole text, not bounded", text, full)
	}
}

// A Hindi answer bounded mid-sentence ends on the danda that closed its last
// whole sentence.
func TestSafety_AHindiAnswerIsBoundedOnASentence(t *testing.T) {
	t.Parallel()
	tokens := []string{" यह पहला वाक्य है।", " यह दूसरा वाक्य है।", " यह तीसरा वाक्य है।"}
	limit := len(tokens[0]) + len(tokens[1]) + 10
	r := newSafetyRig(t, harnessOpts{tokens: tokens},
		func(c *PipelineConfig) { c.MaxResponseChars = limit })
	if _, reason := r.turn(t); reason != ReasonResponseTooLong {
		t.Fatalf("reason %s, want %s", reason, ReasonResponseTooLong)
	}
	var said []string
	for _, s := range r.tts.submissions() {
		said = append(said, s.chunk.Text)
	}
	want := []string{"यह पहला वाक्य है।", "यह दूसरा वाक्य है।"}
	if fmt.Sprint(said) != fmt.Sprint(want) {
		t.Errorf("spoken %q, want %q", said, want)
	}
}

// A mixed English and Hindi answer within its bound is spoken whole.
func TestSafety_AMixedAnswerWithinItsBoundIsWhole(t *testing.T) {
	t.Parallel()
	tokens := []string{" Your balance is", " पाँच सौ रुपये।", " Anything else?"}
	r := newSafetyRig(t, harnessOpts{tokens: tokens, tokenGap: time.Millisecond},
		func(c *PipelineConfig) { c.MaxResponseChars = 1000 })
	if outcome, reason := r.turn(t); outcome != OutcomeCompleted || reason != ReasonOK {
		t.Fatalf("%s (%s), want completed (ok)", outcome, reason)
	}
	var said []string
	for _, s := range r.tts.submissions() {
		said = append(said, s.chunk.Text)
	}
	if got := strings.Join(said, " "); got != "Your balance is पाँच सौ रुपये। Anything else?" {
		t.Errorf("spoken %q", got)
	}
}
