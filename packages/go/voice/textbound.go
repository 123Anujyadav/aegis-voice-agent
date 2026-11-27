package voice

import (
	"unicode"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Cutting text to a bound without breaking a character (VA-8)
// ---------------------------------------------------------------------------
//
// Every text bound in the voice path (the transcript, the answer, the session's
// context window) counts bytes of UTF-8 and cuts text that exceeds it. Cutting
// on a code-point boundary is not enough for the languages this serves: a
// Devanagari syllable is several code points, and a cut inside it changes the
// word the engine and the model read.
//
//   - "नमस्ते" cut after its virama becomes "नमस्": a half-consonant, not a
//     letter of the word;
//   - a consonant cut from its vowel sign ("कि" -> "क") is a different
//     syllable;
//   - a joiner left at the end (U+200D) joins to nothing.
//
// ClipText therefore backs the cut off to the nearest boundary that does not
// split a user-perceived character. It approximates Unicode's extended
// grapheme clusters (UAX #29, with the Indic conjunct rule of Unicode 15.1)
// for the cases that matter here, without a segmentation dependency: it never
// cuts before a combining mark, a joiner or an emoji modifier, nor after a
// zero-width joiner or an Indic virama.

// ClipText returns the longest prefix of s that is at most maxBytes bytes long
// and ends on a character boundary that splits no user-perceived character.
// It returns s unchanged when it fits, and "" when maxBytes is not positive or
// the first character alone is longer.
func ClipText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	for cut > 0 && !clusterBoundary(s, cut) {
		_, size := utf8.DecodeLastRuneInString(s[:cut])
		cut -= size
	}
	return s[:cut]
}

// clusterBoundary reports whether a cut at byte i (a rune start inside s)
// leaves every user-perceived character whole.
func clusterBoundary(s string, i int) bool {
	before, _ := utf8.DecodeLastRuneInString(s[:i])
	after, _ := utf8.DecodeRuneInString(s[i:])
	switch {
	case extendsPrevious(after):
		return false
	case before == zeroWidthJoiner, isVirama(before):
		return false
	}
	return true
}

// extendsPrevious reports a rune that belongs to the character before it:
// a combining mark (Indic vowel signs, nukta, anusvara, virama; accents;
// variation selectors), a joiner, or an emoji skin-tone modifier.
func extendsPrevious(r rune) bool {
	return unicode.Is(unicode.M, r) || r == zeroWidthJoiner || r == zeroWidthNonJoiner ||
		(r >= 0x1F3FB && r <= 0x1F3FF)
}

// isVirama reports the vowel killer of the Indic scripts, after which the next
// consonant joins the same conjunct: Devanagari, Bengali, Gurmukhi, Gujarati,
// Oriya, Tamil, Telugu, Kannada, Malayalam and Sinhala.
func isVirama(r rune) bool {
	switch r {
	case 0x094D, 0x09CD, 0x0A4D, 0x0ACD, 0x0B4D, 0x0BCD, 0x0C4D, 0x0CCD, 0x0D4D, 0x0DCA:
		return true
	}
	return false
}
