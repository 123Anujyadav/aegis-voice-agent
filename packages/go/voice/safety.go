package voice

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
)

// ---------------------------------------------------------------------------
// Untrusted text in, untrusted text out (VA-7)
// ---------------------------------------------------------------------------
//
// The caller's words and the model's words are both untrusted. The pipeline
// guarantees (docs/voice/PROVIDER-CONTRACTS.md §1-2):
//
//   - neither reaches the engine, the model or the voice with control
//     characters in it;
//   - each is bounded (MaxTranscriptChars, MaxResponseChars). A cut transcript
//     is NOT marked Truncated: to the engine that means the caller was cut off
//     mid-thought, and it would ask them to repeat a complete question;
//   - the caller's words reach the model only as a user message, never as the
//     system instruction;
//   - the model's words are only ever spoken: never parsed, never turned into
//     an engine event. The engine's plan is made before generation starts.

// errResponseBounded detaches the speech sink once the answer reaches its
// bound; the turn then stops the model.
var errResponseBounded = errors.New("voice: the answer reached its bound")

// cleanText makes untrusted text safe to hand on:
//
//   - control characters (newlines, escapes, NUL) and the line and paragraph
//     separators U+2028/U+2029 become spaces: a space to a voice and to an
//     intent classifier alike;
//   - every invisible format character (Unicode category Cf) is removed: the
//     bidirectional controls that could spoof a later display, zero-width
//     spaces, the byte-order mark, the soft hyphen, and the tag characters
//     that can smuggle hidden text into a model's input.
//
// The zero-width non-joiner and joiner (U+200C/U+200D) are kept: Indic
// scripts need them to spell words correctly.
func cleanText(s string) string {
	if strings.IndexFunc(s, unsafeRune) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case hiddenRune(r):
			return -1
		case spaceRune(r):
			return ' '
		}
		return r
	}, s)
}

func unsafeRune(r rune) bool { return spaceRune(r) || hiddenRune(r) }

// spaceRune reports a character that becomes a space.
func spaceRune(r rune) bool {
	return unicode.IsControl(r) || r == lineSeparator || r == paragraphSeparator
}

// hiddenRune reports an invisible character removed outright.
func hiddenRune(r rune) bool {
	return unicode.Is(unicode.Cf, r) && r != zeroWidthNonJoiner && r != zeroWidthJoiner
}

const (
	lineSeparator      = 0x2028
	paragraphSeparator = 0x2029
	zeroWidthNonJoiner = 0x200C
	zeroWidthJoiner    = 0x200D
)

// clipText cuts s to at most n bytes, on a character boundary.
func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// boundTranscript applies MaxTranscriptChars, reporting whether it cut.
func (p *Pipeline) boundTranscript(text string) (string, bool) {
	if p.cfg.MaxTranscriptChars <= 0 || len(text) <= p.cfg.MaxTranscriptChars {
		return text, false
	}
	return clipText(text, p.cfg.MaxTranscriptChars), true
}

// generate starts the model, retrying a generation that FAILED TO START up to
// GenerateRetries times while the turn has time left. A generation that has
// started is never retried here: its failure arrives later, mid-stream, after
// the caller may already have heard part of the answer.
func (p *Pipeline) generate(ctx context.Context, spec rt.GenerateSpec, sink rt.Sink) (*rt.Dispatcher, error) {
	backoff := p.cfg.GenerateRetryBackoff
	if backoff == 0 {
		backoff = defaultGenerateRetryBackoff
	}
	for attempt := 0; ; attempt++ {
		d, err := p.cfg.Generator.Generate(ctx, spec, sink)
		if err == nil || attempt >= p.cfg.GenerateRetries || !retryableGeneration(ctx, err) {
			return d, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(backoff):
		}
	}
}

// retryableGeneration reports whether a generation that failed to start may
// be tried again: only when the model was unavailable, and the turn is still
// live. Everything else the runtime classifies (an invariant violation, an
// unknown tier, a closed or shedding runtime) is final — and the runtime has
// already applied its own classified retry, failover and breaker.
//
// The runtime counts a credential failure as unavailable too; it is not
// retried here, because the same key would be refused again.
func retryableGeneration(ctx context.Context, err error) bool {
	if ctx.Err() != nil || !errors.Is(err, rt.ErrProviderUnavailable) {
		return false
	}
	var pe *rt.ProviderError
	return !errors.As(err, &pe) || pe.Kind != rt.KindAuth
}

// admit applies MaxResponseChars to the next piece of the answer. It returns
// what may still be spoken of it, whether the bound is now reached, and — when
// it is — the first character cut off, which decides whether a period at the
// cut ends a sentence.
//
// An answer that ends exactly at the bound is not cut: the bound is reached
// only when more than whitespace arrives beyond it. Whitespace is admitted
// past the bound (it is never spoken), so the chunker still sees the space
// that ends a sentence.
//
// The limit counts bytes of UTF-8, like the context window: equal to
// characters for English, fewer characters for Indic scripts.
func (s *synthesisSink) admit(text string) (string, bool, rune) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bounded {
		return "", true, 0
	}
	if s.limit <= 0 {
		return text, false, 0
	}
	remaining := max(s.limit-s.chars, 0)
	if len(text) <= remaining {
		s.chars += len(text)
		return text, false, 0
	}
	kept := clipText(text, remaining)
	cut := text[len(kept):]
	if strings.TrimSpace(cut) == "" {
		s.chars += len(text)
		return text, false, 0
	}
	s.chars += len(kept)
	s.bounded = true
	next, _ := utf8.DecodeRuneInString(cut)
	return kept, true, next
}

// endAtBound speaks the last of an answer that reached MaxResponseChars.
//
// Every clause the text completes up to the bound is spoken, and the
// unterminated tail is dropped: the caller would hear a fragment
// ("...sentence one. P"). A period at the cut is decided as the stream would
// have decided it, by the character that followed: "Rs 1234." cut from
// "Rs 1234.56" is a fragment, not a sentence. Flush cannot be used for this,
// because it treats the end of its buffer as the end of the text.
//
// If nothing of the answer would be heard at all, the tail is spoken: a cut
// sentence is better than silence, and better than reporting a voice failure
// for text the pipeline dropped itself.
func (s *synthesisSink) endAtBound(kept string, next rune) {
	chunks := s.chunker.Push(kept)
	if unicode.IsSpace(next) {
		chunks = append(chunks, s.chunker.Push(" ")...)
	}
	if len(chunks) == 0 && s.Submitted() == 0 {
		chunks = s.chunker.Flush()
	}
	if n := len(chunks); n > 0 {
		chunks[n-1].IsFinal = true
	}
	_ = s.submit(chunks) //nolint:errcheck // the bound is what is reported; a refusal is recorded by submit
	s.reachedBound()
	// The sink ends the text itself, at once: the dispatcher closes it only
	// when the aborted stream has wound down.
	s.Close(errResponseBounded)
}

// reachedBound marks the answer bounded and wakes the turn, once.
func (s *synthesisSink) reachedBound() {
	s.boundOnce.Do(func() { close(s.overLimit) })
}

// wasBounded reports whether the answer was cut at MaxResponseChars.
func (s *synthesisSink) wasBounded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bounded
}
