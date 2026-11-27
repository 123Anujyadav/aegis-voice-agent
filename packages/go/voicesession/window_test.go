package voicesession

import (
	"strings"
	"testing"
	"unicode/utf8"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
)

// Every string here is a test placeholder, not caller or agent wording.

func TestWindow_KeepsExchangesInOrder(t *testing.T) {
	t.Parallel()
	w := newWindow(DefaultWindowLimits())
	w.add("q1", "a1")
	w.add("q2", "a2")
	got := w.messages()
	want := []rt.Message{
		{Role: rt.RoleUser, Content: "q1"},
		{Role: rt.RoleAssistant, Content: "a1"},
		{Role: rt.RoleUser, Content: "q2"},
		{Role: rt.RoleAssistant, Content: "a2"},
	}
	if len(got) != len(want) {
		t.Fatalf("messages %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Role != want[i].Role || got[i].Content != want[i].Content {
			t.Errorf("message %d is %+v, want %+v", i, got[i], want[i])
		}
	}
}

// The oldest whole exchange goes first when the count cap is passed.
func TestWindow_DropsTheOldestExchangeAtTheCountCap(t *testing.T) {
	t.Parallel()
	w := newWindow(WindowLimits{MaxExchanges: 2, MaxChars: 1000, MaxCharsPerSide: 100})
	w.add("q1", "a1")
	w.add("q2", "a2")
	w.add("q3", "a3")
	got := w.messages()
	if len(got) != 4 || got[0].Content != "q2" || got[3].Content != "a3" {
		t.Fatalf("after three exchanges with a cap of two, the window holds %+v", got)
	}
}

// And when the size cap is passed, whole exchanges go until it holds.
func TestWindow_DropsWholeExchangesAtTheSizeCap(t *testing.T) {
	t.Parallel()
	w := newWindow(WindowLimits{MaxExchanges: 10, MaxChars: 20, MaxCharsPerSide: 10})
	w.add("aaaaa", "bbbbb") // 10
	w.add("ccccc", "ddddd") // 20
	w.add("eeeee", "fffff") // 30 -> drop the first
	if got := w.size(); got != 20 {
		t.Errorf("window size %d, want 20", got)
	}
	got := w.messages()
	if len(got) != 4 || got[0].Content != "ccccc" {
		t.Fatalf("window holds %+v, want the last two exchanges whole", got)
	}
}

// One side longer than its cap is truncated, never allowed to evict history
// on its own.
func TestWindow_TruncatesALongSide(t *testing.T) {
	t.Parallel()
	w := newWindow(WindowLimits{MaxExchanges: 6, MaxChars: 4000, MaxCharsPerSide: 8})
	w.add("short", strings.Repeat("x", 50))
	got := w.messages()
	if len(got) != 2 || got[1].Content != strings.Repeat("x", 8) {
		t.Fatalf("long side kept as %q, want 8 characters", got[1].Content)
	}
}

// Truncation never splits a multi-byte character.
func TestWindow_TruncatesOnACharacterBoundary(t *testing.T) {
	t.Parallel()
	// The unit is the code point (D5): "aé" is two, whatever its bytes.
	if got := clip("aé", 2); got != "aé" {
		t.Errorf("clip(\"aé\", 2) = %q, want it whole", got)
	}
	if got := clip("aé", 1); got != "a" {
		t.Errorf("clip(\"aé\", 1) = %q, want \"a\"", got)
	}
	// Nor a Devanagari syllable (VA-8): स्ते is one character, kept or dropped
	// whole, never left as a half-consonant.
	if got := clip("नमस्ते", 4); got != "नम" {
		t.Errorf("clip of Devanagari to 4 code points = %q, want %q", got, "नम")
	}
	if got := clip("नमस्ते", 6); got != "नमस्ते" {
		t.Errorf("clip of Devanagari to its own 6 code points = %q, want it whole", got)
	}
}

// A Hindi exchange longer than its side's bound is kept cut on a whole
// character; one within it is kept exactly.
func TestWindow_KeepsHindiWhole(t *testing.T) {
	t.Parallel()
	w := newWindow(WindowLimits{MaxExchanges: 6, MaxChars: 4000, MaxCharsPerSide: 40})
	short := "मेरा नाम राज है"
	long := strings.Repeat("नमस्ते ", 10)
	w.add(short, long)
	got := w.messages()
	if len(got) != 2 || got[0].Content != short {
		t.Fatalf("messages %+v, want the short side kept exactly", got)
	}
	if kept := got[1].Content; utf8.RuneCountInString(kept) > 40 || !strings.HasPrefix(long, kept) || strings.HasSuffix(kept, "स्") {
		t.Errorf("the long side was kept as %q (%d code points)", kept, utf8.RuneCountInString(kept))
	}
}

// Half an exchange is not context.
func TestWindow_IgnoresAnExchangeMissingASide(t *testing.T) {
	t.Parallel()
	w := newWindow(DefaultWindowLimits())
	w.add("", "a")
	w.add("q", "")
	if n := len(w.messages()); n != 0 {
		t.Fatalf("half exchanges were kept: %d messages", n)
	}
}

// However long the call, the window stays within its caps.
func TestWindow_ALongCallStaysBounded(t *testing.T) {
	t.Parallel()
	limits := DefaultWindowLimits()
	w := newWindow(limits)
	for i := 0; i < 1000; i++ {
		w.add(strings.Repeat("q", 300), strings.Repeat("a", 900))
		if len(w.exchanges) > limits.MaxExchanges || w.size() > limits.MaxChars {
			t.Fatalf("after %d exchanges the window holds %d exchanges, %d characters", i+1, len(w.exchanges), w.size())
		}
	}
}

// The rendered messages are a copy: changing them does not change the window.
func TestWindow_MessagesAreACopy(t *testing.T) {
	t.Parallel()
	w := newWindow(DefaultWindowLimits())
	w.add("q", "a")
	m := w.messages()
	m[0].Content = "changed"
	if w.messages()[0].Content != "q" {
		t.Fatal("editing the rendered messages edited the window")
	}
}

func TestWindow_ClearDiscardsEverything(t *testing.T) {
	t.Parallel()
	w := newWindow(DefaultWindowLimits())
	w.add("q", "a")
	w.clear()
	if len(w.messages()) != 0 || w.size() != 0 {
		t.Fatal("the window kept context after clear")
	}
}
