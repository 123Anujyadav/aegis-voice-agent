package voice

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	speech "github.com/callscreen/callscreen-platform/packages/go/speech"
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
//   - invisible characters that can spoof a later display of the text are
//     removed: the bidirectional controls (U+200E/U+200F, U+202A-U+202E,
//     U+2066-U+2069), the zero-width space U+200B and the byte-order mark
//     U+FEFF.
//
// The zero-width joiner and non-joiner (U+200C/U+200D) are kept: Indic
// scripts need them to spell words correctly.
func cleanText(s string) string {
	if strings.IndexFunc(s, unsafeRune) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		switch {
		case hiddenRune(r):
			return -1
		case unicode.IsControl(r), r == '\u2028', r == '\u2029':
			return ' '
		}
		return r
	}, s)
}

func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || hiddenRune(r)
}

// hiddenRune reports an invisible character removed outright.
func hiddenRune(r rune) bool {
	switch {
	case r == '\u200B', r == '\u200E', r == '\u200F', r == '\uFEFF':
		return true
	case r >= '\u202A' && r <= '\u202E', r >= '\u2066' && r <= '\u2069':
		return true
	}
	return false
}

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
func retryableGeneration(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errors.Is(err, rt.ErrProviderUnavailable)
}

// admit applies MaxResponseChars to the next piece of the answer: what may
// still be spoken of it, and whether the bound is now reached. An answer that
// ends exactly at the bound is not cut: the bound is reached only when more
// text arrives than fits.
//
// The limit counts bytes of UTF-8, like the context window: equal to
// characters for English, fewer characters for Indic scripts.
func (s *synthesisSink) admit(text string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bounded {
		return "", true
	}
	if s.limit <= 0 {
		return text, false
	}
	remaining := s.limit - s.chars
	if len(text) <= remaining {
		s.chars += len(text)
		return text, false
	}
	text = clipText(text, remaining)
	s.chars += len(text)
	s.bounded = true
	return text, true
}

// withoutFragment drops a flushed tail that no terminator ended — the words cut
// off at MaxResponseChars — and marks the clause before it the last.
func withoutFragment(chunks []speech.Chunk) []speech.Chunk {
	n := len(chunks)
	if n == 0 || chunks[n-1].Terminator != 0 {
		return chunks
	}
	chunks = chunks[:n-1]
	if n > 1 {
		chunks[n-2].IsFinal = true
	}
	return chunks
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
