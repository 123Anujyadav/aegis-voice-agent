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
// context window) counts Unicode code points (owner decision D5, VA-9) — never
// bytes, which gave a Hindi caller about a quarter of an English caller's room
// — and cuts text that exceeds it. Cutting on a code-point boundary is not
// enough for the languages this serves: a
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
// split a user-perceived character. It follows Unicode's extended grapheme
// cluster rules (UAX #29) for the cases that matter here, without a
// segmentation dependency. It never cuts:
//
//   - before a combining mark, a joiner or an emoji modifier (GB9, GB9a);
//   - after a zero-width joiner;
//   - between a virama and the consonant it joins (GB9c, Unicode 15.1): only
//     for the six scripts Unicode treats so (Devanagari, Bengali, Gujarati,
//     Oriya, Telugu, Malayalam), and only when a letter of the same script
//     follows. A word that ends in a virama ("जगत्", the Tamil pulli in
//     "நான்") ends there, and a cut after it keeps the word whole.
//
// Not handled: a pair of regional indicators (a flag) can be split, leaving
// one unpaired indicator; flags are not expected in speech.

// ClipText returns the longest prefix of s that is at most maxChars Unicode
// code points long and ends on a boundary that splits no user-perceived
// character. It returns s unchanged when it fits, and "" when maxChars is not
// positive or the first character alone is longer.
func ClipText(s string, maxChars int) string {
	if maxChars <= 0 {
		if s == "" {
			return s
		}
		return ""
	}
	cut, n := 0, 0
	for cut < len(s) && n < maxChars {
		_, size := utf8.DecodeRuneInString(s[cut:])
		cut += size
		n++
	}
	if cut == len(s) {
		return s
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
	case before == zeroWidthJoiner:
		return false
	case conjunctLinker(before) && unicode.IsLetter(after) && sameBlock(before, after):
		return false
	}
	return true
}

// sameBlock reports two runes in the same 128-code-point block, which for the
// Indic scripts is the same script.
func sameBlock(a, b rune) bool { return a&^0x7F == b&^0x7F }

// extendsPrevious reports a rune that belongs to the character before it:
// a combining mark (Indic vowel signs, nukta, anusvara, virama; accents;
// variation selectors), a joiner, or an emoji skin-tone modifier.
func extendsPrevious(r rune) bool {
	return unicode.Is(unicode.M, r) || r == zeroWidthJoiner || r == zeroWidthNonJoiner ||
		(r >= 0x1F3FB && r <= 0x1F3FF)
}

// conjunctLinker reports a virama Unicode 15.1 treats as joining the next
// consonant into one character (Indic_Conjunct_Break=Linker): Devanagari,
// Bengali, Gujarati, Oriya, Telugu and Malayalam. Other scripts' viramas
// (Tamil's pulli, Gurmukhi, Kannada, Sinhala) are marks that end their
// character; GB9 already keeps them with the consonant before them.
func conjunctLinker(r rune) bool {
	switch r {
	case 0x094D, 0x09CD, 0x0ACD, 0x0B4D, 0x0C4D, 0x0D4D:
		return true
	}
	return false
}
