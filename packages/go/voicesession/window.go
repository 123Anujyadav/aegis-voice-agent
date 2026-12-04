package voicesession

import (
	"unicode/utf8"

	rt "github.com/callscreen/callscreen-platform/packages/go/runtime"
	voice "github.com/callscreen/callscreen-platform/packages/go/voice"
)

// WindowLimits bound the call's context window. Defaults and their reasons:
// docs/voice/VA-5-SESSION-ORCHESTRATOR-DESIGN.md §9.1.
type WindowLimits struct {
	// MaxExchanges is how many answered exchanges are kept.
	MaxExchanges int

	// MaxChars bounds the whole window, both sides of every exchange.
	MaxChars int

	// MaxCharsPerSide truncates each side of an exchange.
	//
	// Every limit here counts Unicode code points (owner decision D5, VA-9):
	// never bytes, which gave Hindi about a quarter of English's room.
	MaxCharsPerSide int
}

// DefaultWindowLimits returns the recommended limits.
func DefaultWindowLimits() WindowLimits {
	return WindowLimits{MaxExchanges: 6, MaxChars: 4000, MaxCharsPerSide: 1000}
}

// exchange is one caller utterance and the agent's answer to it. Both are the
// caller's and the agent's words: never logged, stored or reported.
type exchange struct {
	caller, agent string
}

func (e exchange) size() int {
	return utf8.RuneCountInString(e.caller) + utf8.RuneCountInString(e.agent)
}

// window is the call's bounded, in-memory context.
//
// OWNED BY THE SESSION ACTOR. Only the actor adds to it; the pipeline's turn
// goroutines read the immutable message list it publishes (Session.history).
// It never grows past its limits, whatever the call's length, and it dies
// with the call.
type window struct {
	limits    WindowLimits
	exchanges []exchange
}

func newWindow(limits WindowLimits) *window {
	return &window{limits: limits}
}

// add keeps an answered exchange, dropping the oldest whole exchanges until
// both caps hold. An exchange is never split: a question without its answer
// misleads a model more than a missing one.
func (w *window) add(caller, agent string) {
	e := exchange{caller: clip(caller, w.limits.MaxCharsPerSide), agent: clip(agent, w.limits.MaxCharsPerSide)}
	if e.caller == "" || e.agent == "" {
		return
	}
	w.exchanges = append(w.exchanges, e)
	for len(w.exchanges) > 0 && (len(w.exchanges) > w.limits.MaxExchanges || w.size() > w.limits.MaxChars) {
		w.exchanges[0] = exchange{} // release the words now, not when the array is reallocated
		w.exchanges = w.exchanges[1:]
	}
}

func (w *window) size() int {
	n := 0
	for _, e := range w.exchanges {
		n += e.size()
	}
	return n
}

// messages renders the window for the model, oldest first, as a new slice.
func (w *window) messages() []rt.Message {
	out := make([]rt.Message, 0, 2*len(w.exchanges))
	for _, e := range w.exchanges {
		out = append(out,
			rt.Message{Role: rt.RoleUser, Content: e.caller},
			rt.Message{Role: rt.RoleAssistant, Content: e.agent},
		)
	}
	return out
}

// clear discards everything, at the end of the call.
func (w *window) clear() {
	for i := range w.exchanges {
		w.exchanges[i] = exchange{}
	}
	w.exchanges = nil
}

// clip truncates to at most n code points, never inside a user-perceived
// character.
func clip(s string, n int) string {
	if n <= 0 {
		return s
	}
	// The same cut as the pipeline's bounds: never inside a character, so a
	// Devanagari syllable is kept whole or dropped whole (VA-8).
	return voice.ClipText(s, n)
}
