# What a session orchestrator must do for the voice loop (G2)

- **Status:** documentation, 2026-11-21.
  - It records what the real conversation engine needs and the voice pipeline does not supply.
  - The responsibilities are modelled, in tests only, by `packages/go/voice/callflow_driver_test.go` (`callDriver`).
  - **No production orchestration exists, and none is authorised.** This is the specification a future session orchestrator must meet. It is not an implementation.
- **Source:**
  - the real `conversation` engine (frozen module), run with `DefaultConfig` and a deterministic classifier;
  - `voice.Pipeline` at `main` `0122752` plus the G1 fix (`490fe9e`).
  - Every behaviour below was observed in those tests.

## 1. The gap

The pipeline sends the engine exactly one kind of event: the caller's utterance (`pipeline.go`, `runTurn`). The engine needs the whole call lifecycle. Without it:

| Missing | What the engine does instead |
|---|---|
| Call start | Ignores the caller (`overlap_denied`) and stays idle |
| Greeting finished | Queues the caller (`floor_queued`) |
| Answer finished | Stays in `speaking` after every answer; the next turn is then handled as an overlap |
| Silence, barge-in, timeout, fault, hang-up | None of this reaches the dialogue policy |

## 2. Responsibilities

| # | When (pipeline or call signal) | The orchestrator sends | The engine's answer (observed) |
|---|---|---|---|
| R1 | The call is connected and the agent may speak first | `EventStart` | `respond` (`greeting`); state `greeting` |
| R2 | The greeting has finished playing | `EventGreetingComplete` | `wait` (`awaiting_caller`); state `listening` |
| R3 | A turn completed and its answer finished playing (`OutcomeCompleted`) | `EventSpeechComplete` | `wait`; state `listening` |
| R4 | The caller talked over the agent (`OutcomeInterrupted`) | `EventInterrupt` with `InterruptionUser` | `ignore` (`interrupted_user`); state `listening` |
| R5 | A silence window passed with no caller speech | `EventSilence` | `wait` (`silence`); state `waiting`. Later silences are ignored (`silence_ignored`) |
| R6 | A turn exceeded its budget (`OutcomeTimeout`) | `EventTimeout` | From `listening`: `end` (`timeout`); state `timeout` (terminal). **From `speaking`: refused (G3).** |
| R7 | A provider failed the turn (`OutcomeFailed`) | `EventFault` | `wait` (`fault`); state `error` (recoverable) |
| R8 | The caller hung up, or the call was disconnected | `EventHangup` | `end` (`hangup`); state `ended` |
| R9 | `OutcomeCancelled`, `OutcomeDenied` | No lifecycle event is defined | A product decision |

**Cross-cutting duties:**
- **Serialise.** `conversation.Conversation.Handle` takes no lock. The pipeline calls the planner on its own goroutine, and lifecycle events arrive from others, so every event must go through one lock (as `callDriver.deliver` does).
- **Order.** Send speech-complete only after the answer it ends. The engine refuses a speech-complete when it is already listening ("already in state listening"). `TestCallDriver_SerialisesPipelineAndLifecycle` shows the refusal under random order.
- **Speak what is planned.** The pipeline speaks only `respond` plans that follow an utterance. A greeting (R1), a `clarify` and an `end` have no path to speech today (§3, G5 and G4).

## 3. Known gaps and defects (not fixed; each needs a decision)

| ID | What | Where | Needs |
|---|---|---|---|
| G1 | The recogniser's confidence was not passed, so every utterance was noise | `voice` | **Fixed:** `490fe9e` (owner-approved) |
| G2 | The lifecycle events in §2 are not sent by any production component | No orchestrator exists | Owner approval to build one (VA-5 or a new task) |
| G3 | `EventTimeout` while the engine is `speaking` is refused: "invalid state transition: speaking -> timeout is not declared". The engine still returns `end` | `conversation` (frozen) | **A freeze exception** for the conversation module (future owner decision) |
| G4 | No caller-facing behaviour for failure or silence:<br>• a failed turn ends without a word;<br>• silence moves the engine to `waiting` and later silences are ignored, with no reprompt and no polite end;<br>• a `clarify` plan is not spoken | `voice` (the pipeline speaks `respond` only); the engine's silence policy | **A product decision** on wording and behaviour. None is invented here |
| G5 | The pipeline cannot speak first. There is no agent-initiated turn, so the engine's greeting plan cannot be spoken | `voice` | A design decision (part of VA-5) |

## 4. What the tests prove, and what they do not

**Proven** (with deterministic test doubles: scripted audio intelligence, stand-in recogniser and synthesiser, scripted generator and governor, and the real engine with a fixed classifier):
- the engine's decisions for every event in §2;
- that serialisation keeps concurrent delivery race-free (`-race`, in a Linux container);
- that the pipeline passes confidence through (G1).

**Not proven:**
- real audio, real recognition or synthesis, or a real language model;
- latency;
- telephony;
- the conversation store;
- any production orchestrator.
