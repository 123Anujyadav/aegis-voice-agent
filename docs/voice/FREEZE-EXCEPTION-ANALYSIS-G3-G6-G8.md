# G3, G6 and G8: freeze-exception analysis

- **Status:** analysis for an owner decision, 2026-11-21. **Nothing here is implemented.** No frozen module was changed.
- **Scope:** the three gaps that live in the frozen conversation engine (`packages/go/conversation`), recorded in [`SESSION-ORCHESTRATOR-RESPONSIBILITIES.md`](SESSION-ORCHESTRATOR-RESPONSIBILITIES.md).
- **Method:**
  - The cause of each gap was read in the engine source at `main` `0122752`; that module is unchanged on this branch.
  - Each alternative was then run against the real engine with a throwaway probe test, using the test call driver and `DefaultConfig` with a fixed classifier. The probe was deleted and is not committed; its output is quoted below.
  - Where a claim was inferred from the transition table rather than run, it says so.
- **Recommendation:** none of the three needs a freeze exception for the first production orchestrator (VA-5). Each has a verified orchestrator-side policy. The smallest exception for each is still specified exactly, should you prefer to change the engine.

## G3: a timeout while the agent is speaking is refused

**Observed (probe):**
```
utterance                   plan=respond reason="intent_accepted" state=speaking err=<nil>
G3: timeout while speaking  plan=end     reason="timeout"         state=speaking
                            err=runtime: invalid state transition: speaking -> timeout is not declared
```
The engine also returns a plan (`end`) together with the error, so an orchestrator that ignores the error would act on a plan the engine never adopted.

**Cause:**
- `conversation/engine.go`, `Handle`, `case EventTimeout`: the engine always transitions to `StateTimeout`.
- `conversation/state.go`, `transitionTable`: `StateSpeaking` declares no `StateTimeout` edge. Neither do `StateGreeting`, `StateThinking` or `StateInterrupted`.

**Smallest freeze exception** (one edge, plus the engine's table tests):
```go
// conversation/state.go, transitionTable
StateSpeaking: {
    StateListening, StateClarification, StateConfirmation, StateQuestion,
    StateWaiting, StateInterrupted, StateEnded, StateError,
    StateTransferred, StateEscalated,
    StateTimeout, // G3: a call-level timeout may end the call mid-answer
},
```
The three properties `TestStateMachine_TableIsWellFormed` asserts still hold:
- every state is reachable from idle;
- every non-terminal state reaches a terminal one;
- terminal states have no edges.

The generated state diagram would change by one edge.

**Alternative without a freeze exception** (verified):
```
alt: speech-complete first                  plan=wait    reason="awaiting_caller" state=listening
alt: next utterance (turn timeout != call)  plan=respond reason="intent_accepted" state=speaking
```
- **A pipeline turn timeout is not the engine's timeout.**
  - `EventTimeout` is terminal: it ends the conversation in `timeout`.
  - The pipeline's `TurnTimeout` reclaims one turn: one stalled provider (G7).
  - Mapping one onto the other would end the whole call for one slow answer.
- **The orchestrator therefore closes a timed-out turn as it closes any planned turn,** with R3 (`EventSpeechComplete`). The engine returns to `listening` and the call continues.
- **It sends `EventTimeout` only for a call-level inactivity budget, and only from an awaiting state.** Every awaiting state declares the edge.
- **If it must end the call while the agent is speaking,** it sends speech-complete first and then the timeout.

**Recommendation:** the alternative. No exception.

## G6: after a silence the caller is not heard

**Observed (probe):**
```
silence                       plan=wait   reason="silence"        state=waiting
G6: utterance while waiting   plan=ignore reason="overlap_denied" state=waiting
```

**Cause:**
- `conversation/engine.go`, `handleSilence`, moves any awaiting state to `StateWaiting`.
- `handleUtterance` treats every state that is not awaiting as an overlap: "an utterance arriving while the agent holds the floor is an overlap".
- `conversation/state.go`, `IsAwaiting`, does not include `StateWaiting`. The turn manager then denies the overlap.
- `waiting` declares edges to `listening` and `thinking`, but no event handler takes them on an utterance.

**Smallest freeze exception: option 1, one line.** Treat `waiting` as an awaiting state:
```go
// conversation/state.go, IsAwaiting
case StateListening, StateClarification, StateConfirmation, StateQuestion, StateWaiting:
```
- `IsAwaiting` has exactly two callers, `handleSilence` and `handleUtterance`.
- **For an utterance:** `handleUtterance` goes to `thinking` first, and `waiting -> thinking` is declared. On paper, the caller is then heard and answered.
- **For a second silence:** `handleSilence` would answer `wait (silence)` rather than `ignore (silence_ignored)`. It makes no transition, because `waiting -> waiting` is not declared and `CanGo` is checked first.

**Option 2, about six lines:** a guarded branch at the top of `handleUtterance` that moves `waiting -> listening` before the `IsAwaiting` check. It needs a new `Trigger` constant, because none of the existing sixteen names a resumption. It is more explicit in the trace, and larger.

**Neither option was run.** Running either means editing the frozen module, which is not authorised. Both would be proven by engine tests under the exception.

**Alternatives without a freeze exception:**
- **B, recommended first (verified): do not send `EventSilence`.**
  - The orchestrator owns the silence timers and the reprompt and goodbye policy (G4). The engine stays in its awaiting state, where the caller is always heard:
    ```
    alt B (no R5): utterance   plan=respond reason="intent_accepted" state=speaking
    ```
  - Prolonged silence ends the call with `EventTimeout`, which every awaiting state declares.
- **A (verified for the common case): after a silence, speak the approved reprompt, then send speech-complete.** The engine goes `waiting -> listening`:
  ```
  silence                                    plan=wait    reason="silence"         state=waiting
  alt A: speech-complete (reprompt spoken)   plan=wait    reason="awaiting_caller" state=listening
  alt A: then utterance                      plan=respond reason="intent_accepted" state=speaking
  ```
  It was also verified after a noise clarification (`noise_repeat`, which sets no constrained expectation).
- **Inferred limitation of A** (from the table, not run):
  - If the last plan set a constrained expectation (disambiguation, yes/no or slot), speech-complete from `waiting` targets `clarification`, `confirmation` or `question`.
  - `waiting` declares none of those edges, so the engine would refuse it.
  - A is therefore safe only when the orchestrator knows the last plan set no expectation. `Plan.Expectation` tells it.

**Recommendation:** B for VA-5 (no exception), with silence behaviour owned by the orchestrator and the wording left to the G4 proposal. Reconsider the exception only if the engine should account for silence itself.

## G8: after a fault the engine never recovers

**Observed (probe):**
```
G8: fault while speaking     plan=wait   reason="fault"       state=error
G8: utterance in error       plan=ignore reason="backchannel" state=error
Recover with NO snapshot     err=<nil> state=escalated
```

**Cause:**
- `conversation/engine.go`, `Handle`, `case EventFault`: the engine enters `StateError`.
- No event returns it to `listening`: speech-complete is refused (`error -> listening` is not declared), and an utterance is treated as an overlap. Only a hang-up (to `ended`) or an escalating interruption (to `escalated`) leaves it.
- **Recovery does exist, as a method rather than an event.** `Conversation.Recover()` takes `error -> recovery -> listening` and restores the latest context snapshot.
- With no snapshot, `Recover()` escalates: a terminal handover, which on this platform means the call goes to a human or an emergency path.
- **The engine never takes a snapshot itself.** `ContextEngine.TakeSnapshot` is public, through `Conversation.Context()`.

**Smallest freeze exception:** none is needed. If you wanted the engine to recover without a snapshot, the change would be in `Recover()` (restore nothing and re-enter `listening`). That deliberately reverses the engine's documented rule: "a recovery that leaves the agent with partial state is worse than a handover". It is not recommended.

**Alternative without a freeze exception (verified):**
```
snapshot 1 taken at the turn boundary
utterance                     plan=respond reason="intent_accepted" state=speaking
fault while speaking          plan=wait    reason="fault"           state=error
alt: Recover WITH snapshot    err=<nil> state=listening
alt: next utterance           plan=respond reason="intent_accepted" state=speaking
alt: speech-complete          plan=wait    reason="awaiting_caller" state=listening
```
- The orchestrator takes a context snapshot at every turn boundary, when the engine has returned to `listening`.
  - The label is a fixed code, never caller content.
  - Snapshots are bounded: `MaxSnapshots` defaults to 8 and `MaxEntriesPerScope` to 256, and each copies only the conversation and session scopes.
- On a provider fault it sends `EventFault` and then calls `Recover()`, on the actor goroutine that serialises every event.
- The engine returns to `listening` with its context as it was at the last good turn boundary, and the fault is counted in the engine's own metrics.
- **This replaces the VA-3 "candidate policy"** (closing a failed turn as if it were spoken), which skipped the engine's fault accounting.

**Recommendation:** the alternative. No exception.

## Summary for the owner

| Gap | Smallest freeze exception | Verified alternative (no exception) | Recommended |
|---|---|---|---|
| G3 | Add `StateTimeout` to `StateSpeaking`'s edges (one line) | Close a timed-out turn with speech-complete; send `EventTimeout` only for call-level inactivity, from an awaiting state | Alternative |
| G6 | Add `StateWaiting` to `IsAwaiting` (one line; untested). Larger option: resume `waiting -> listening` in `handleUtterance` | Do not send `EventSilence`; the orchestrator owns silence (B). Or speak a reprompt, then speech-complete (A, only without a constrained expectation) | Alternative B |
| G8 | None needed | Snapshot at each turn boundary; on a fault send `EventFault`, then `Recover()` | Alternative |

**Owner decision requested:** confirm the three alternatives for VA-5, or approve a specific freeze exception. If an exception is approved, it will be a separate commit in `packages/go/conversation` with its own tests, made only after that approval.
