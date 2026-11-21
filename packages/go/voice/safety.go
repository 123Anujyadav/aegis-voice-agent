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

// cleanText replaces every control character with a space. A newline is a
// space to a voice and to an intent classifier alike; an escape sequence or a
// NUL is nothing either should see.
func cleanText(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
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
		if err == nil || attempt >= p.cfg.GenerateRetries {
			return d, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(backoff):
		}
	}
}

// admit applies MaxResponseChars to the next piece of the answer: what may
// still be spoken of it, and whether the bound is now reached.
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
	if len(text) < remaining {
		s.chars += len(text)
		return text, false
	}
	text = clipText(text, remaining)
	s.chars += len(text)
	s.bounded = true
	return text, true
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
