package voice

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	media "github.com/callscreen/callscreen-platform/packages/go/media"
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

// rc counts code points, the unit of every text limit (D5).
func rc(s string) int { return utf8.RuneCountInString(s) }

func TestClipText_KeepsEveryCharacterWhole(t *testing.T) {
	t.Parallel()
	namaste := "नमस्ते" // न म स ् त े: six code points, eighteen bytes
	for _, c := range []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"english fits", "hello world", 11, "hello world"},
		{"english cut", "hello world", 7, "hello w"},
		{"nothing allowed", "hello", 0, ""},
		{"accent kept with its letter", "cafe" + string(rune(0x0301)) + "s", 4, "caf"},

		// The conjunct स्ते is one character: a cut anywhere inside it drops it whole.
		{"hindi one letter", namaste, 1, "न"},
		{"hindi two letters", namaste, 2, "नम"},
		{"hindi not before the virama", namaste, 3, "नम"},
		{"hindi not after the virama", namaste, 4, "नम"},
		{"hindi not before the vowel sign", namaste, 5, "नम"},
		{"hindi whole", namaste, 6, namaste},
		{"a vowel sign stays on its consonant", "कि", 1, ""},
		{"bengali conjunct", "ক্ষ", 2, ""},

		// A word that ends in a virama ends there (GB9c joins only a following
		// consonant): the cut keeps it whole (VA-8 review M1).
		{"hindi word ending in a virama", "जगत् है", rc("जगत्"), "जगत्"},
		{"hindi word ending in a virama, then a space", "जगत् है", rc("जगत् "), "जगत् "},
		{"tamil words end in the pulli", "நான் என்", rc("நான்"), "நான்"},
		{"tamil after the first word", "நான் என்", rc("நான் "), "நான் "},
		// Tamil's pulli does not join a conjunct in Unicode: its words split there.
		{"tamil pulli does not link", "க்ஷ", rc("க்"), "க்"},

		// A zero-width joiner joins the half-form to the next consonant.
		{"not after a joiner", "a क्" + zwj + "ष", 5, "a "},
		{"not before a joiner", "a क्" + zwj + "ष", 4, "a "},
		{"the joined pair whole", "a क्" + zwj + "ष", 6, "a क्" + zwj + "ष"},
		// A non-joiner ends the half-form: the cluster ends after it.
		{"after a non-joiner", "र्" + zwnj + "य", 3, "र्" + zwnj},
		{"not before a non-joiner", "र्" + zwnj + "य", 2, ""},

		{"mixed, cut inside a hindi word", "Call me at नौ बजे", 12, "Call me at "},
		{"mixed, cut after a hindi word", "Call me at नौ बजे", 13, "Call me at नौ"},
		{"mixed, cut inside the next hindi word", "Call me at नौ बजे", 16, "Call me at नौ ब"},
		{"emoji modifier kept with its emoji", "ok 👍🏽", 4, "ok "},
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
		for n := 0; n <= rc(s)+1; n++ {
			got := ClipText(s, n)
			switch {
			case !strings.HasPrefix(s, got):
				t.Fatalf("ClipText(%q, %d) = %q is not a prefix", s, n, got)
			case rc(got) > n:
				t.Fatalf("ClipText(%q, %d) = %q is %d code points", s, n, got, rc(got))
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
	for _, bound := range []int{15, 16, 17, 18, 20, 21} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			t.Parallel()
			r := newSafetyRig(t, harnessOpts{segments: finalSaying(said)},
				func(c *PipelineConfig) { c.MaxTranscriptChars = bound })
			r.turn(t)
			r.planner.mu.Lock()
			text := r.planner.events[0].Utterance.Text
			r.planner.mu.Unlock()
			if rc(text) > bound || !strings.HasPrefix(said, text) || !clusterBoundary(said, len(text)) {
				t.Errorf("the engine got %q (%d code points) for a bound of %d", text, rc(text), bound)
			}
			if !strings.Contains(text, zwj) && rc(text) > rc("नमस्ते क्"+zwj+"षमा") {
				t.Error("the joiner was removed from the caller's words")
			}
		})
	}
}

// An answer that ends exactly at the bound, then only a space, is not cut —
// in Hindi too, where the last word ends in a virama (VA-8 review M1).
func TestSafety_AHindiAnswerEndingAtTheBoundIsNotCut(t *testing.T) {
	t.Parallel()
	s := &synthesisSink{limit: rc("नमस्ते जगत्"), overLimit: make(chan struct{})}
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
	limit := rc(tokens[0]) + rc(tokens[1]) + 3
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

// D5: the limit counts code points. A Hindi utterance under 1,000 code points
// but over 1,000 bytes, which the byte count used to cut, reaches the engine
// whole under a 1,000-character limit.
func TestSafety_AHindiTranscriptWithinItsCharacterLimitIsWhole(t *testing.T) {
	t.Parallel()
	said := strings.TrimSpace(strings.Repeat("मैं अपना बैलेंस जानना चाहता हूँ ", 22))
	if rc(said) > 1000 || len(said) <= 1000 {
		t.Fatalf("the placeholder is %d code points and %d bytes; want at most 1,000 and over 1,000", rc(said), len(said))
	}
	r := newSafetyRig(t, harnessOpts{segments: finalSaying(said)},
		func(c *PipelineConfig) { c.MaxTranscriptChars = 1000 })
	r.turn(t)
	r.planner.mu.Lock()
	text := r.planner.events[0].Utterance.Text
	r.planner.mu.Unlock()
	if text != said {
		t.Errorf("the engine got %d of %d code points", rc(text), rc(said))
	}
	if r.reports.first(t, 5*time.Second).TranscriptCut {
		t.Error("a transcript within its character limit was reported cut")
	}
}

// D6: voice.Config's limits are an outer ceiling on a pipeline's, never a
// refusal, and the configuration keeps its fields, defaults and validation.
func TestConfig_TheTextLimitsAreAnOuterCeiling(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig(media.PCM16Mono16k())
	if cfg.MaxTranscriptChars != 4096 || cfg.MaxResponseChars != 8192 {
		t.Fatalf("the defaults changed: %d / %d", cfg.MaxTranscriptChars, cfg.MaxResponseChars)
	}
	for _, c := range []struct {
		name             string
		pipeline, config int
		want             int
	}{
		{"an unbounded pipeline takes the ceiling", 0, 4096, 4096},
		{"a smaller pipeline limit is kept", 1000, 4096, 1000},
		{"a larger pipeline limit is lowered", 5000, 4096, 4096},
		{"no ceiling leaves the pipeline's", 1000, 0, 1000},
	} {
		cfg.MaxTranscriptChars, cfg.MaxResponseChars = c.config, c.config
		got := cfg.ApplyTextCeiling(PipelineConfig{MaxTranscriptChars: c.pipeline, MaxResponseChars: c.pipeline})
		if got.MaxTranscriptChars != c.want || got.MaxResponseChars != c.want {
			t.Errorf("%s: got %d / %d, want %d", c.name, got.MaxTranscriptChars, got.MaxResponseChars, c.want)
		}
	}
	cfg.MaxTranscriptChars = 0
	if cfg.Validate() == nil {
		t.Error("a zero ceiling is no longer refused by validation")
	}
}
