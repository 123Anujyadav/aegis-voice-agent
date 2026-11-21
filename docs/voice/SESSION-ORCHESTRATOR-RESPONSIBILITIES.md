# What a session orchestrator must do for the voice loop (G2)

- **Status:** documentation, 2026-11-21.
  - It records what the real conversation engine needs and the voice pipeline does not supply.
  - The responsibilities are modelled, in tests only, by `packages/go/voice/callflow_driver_test.go` (`callDriver`).
  - **No production orchestration exists, and none is authorised.** This is the specification a future session orchestrator must meet. It is not an implementation.
- **Source:**
  - the real `conversation` engine (frozen module), run with `DefaultConfig` and a deterministic classifier;
  - `voice.Pipeline` at `main` `0122752` plus the G1 fix (`490fe9e`).
  - Every behaviour below was observed at that commit. R1-R4, R6 (from listening), R7 and R8 are asserted by the driver tests. G3, the later-silence behaviour of R5, G6 and G8 were observed in exploratory runs and are deliberately not asserted (asserting a defect would establish it as intended).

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
| R3 | A turn reported `completed` with `TurnReport.Planned` true has ended, and its answer finished playing. An unplanned turn (empty or failed recognition) left the engine listening, and the engine refuses the event. What closes a planned turn that timed out, failed or was denied is the orchestrator's policy (VA-5 design §8) | `EventSpeechComplete` | `wait`; state `listening` |
| R4 | The caller talked over the agent: the session's **state-change event `speaking -> interrupted`**, NOT the turn outcome (see "Order" below) | `EventInterrupt` with `InterruptionUser` | `ignore` (`interrupted_user`); state `listening` |
| R5 | A silence window passed with no caller speech | `EventSilence` | `wait` (`silence`); state `waiting`. Later silences are ignored (`silence_ignored`), and a later caller utterance is ignored too (G6) |
| R6 | A turn exceeded its budget | `EventTimeout` | From `listening`: `end` (`timeout`); state `timeout` (terminal). **From `speaking`: refused (G3).** The pipeline reports `OutcomeTimeout` (`turn_timeout`) since the G7 fix |
| R7 | A provider failed a turn the engine had planned (`OutcomeFailed` with `Planned`; `TurnReport.Stage` says where). **Not** for a failure before planning (a recogniser fault): the engine is still listening, and a fault would strand it in `error` for a caller it never heard | `EventFault` | `wait` (`fault`); state `error`. Recovered with `Recover()` and a snapshot (see the freeze analysis, G8) |
| R8 | The caller hung up, or the call was disconnected | `EventHangup` | `end` (`hangup`); state `ended` |
| R9 | `OutcomeCancelled`, `OutcomeDenied` | No lifecycle event is defined | A product decision |

**Cross-cutting duties:**
- **Serialise.** `conversation.Conversation.Handle` takes no lock. The pipeline calls the planner on its own goroutine, and lifecycle events arrive from others, so every event must go through one lock (as `callDriver.deliver` does).
- **Order.** Send speech-complete only after the answer it ends. The engine refuses a speech-complete when it is already listening ("already in state listening"). `TestCallDriver_SerialisesPipelineAndLifecycle` tolerates the refusal under random order.
- **Take the barge-in from the state-change event, not the turn outcome (G9).**
  - The barge-in moves the session `speaking -> interrupted -> listening` on the ingest goroutine. The FSM publishes each state change synchronously, in that order, before the next frame can open the caller's next turn.
  - The interrupted turn reports `OnTurnComplete(interrupted)` later, from its own goroutine. By then the caller's barge-in speech may already have become the next turn.
  - An orchestrator that waits for the outcome tells the engine too late. The engine, still `speaking`, drops what the caller said as a backchannel.
  - `TestCallFlow_BargeInHandsTheFloorBackToTheCaller` drives R4 from the state-change event. It shows the caller's barge-in speech answered, and its outcomes are compared as a set.
  - This was found as that test's flake under `-race`: observer reasons arrived as `[ok, barge_in]`.
  - The handler runs ON the ingest goroutine, while the pipeline holds its floor lock (`bargein.go`). It must be quick and must not call back into the pipeline (for example `Cancel`), or it stalls the audio path or deadlocks. "In transition order" holds per goroutine: the FSM publishes outside its own lock.
- **Speak what is planned.** The pipeline speaks only `respond` plans that follow an utterance. A greeting (R1), a `clarify` and an `end` have no path to speech today (§3, G5 and G4).

## 3. Known gaps and defects (not fixed; each needs a decision)

| ID | What | Where | Needs |
|---|---|---|---|
| G1 | The recogniser's confidence was not passed, so every utterance was noise | `voice` | **Fixed:** `490fe9e` (owner-approved) |
| G2 | The lifecycle events in §2 are not sent by any production component | No orchestrator exists | Owner approval to build one (VA-5 or a new task) |
| G3 | `EventTimeout` while the engine is `speaking` is refused: "invalid state transition: speaking -> timeout is not declared". The engine still returns `end` | `conversation` (frozen) | Verified alternative needing no exception: close a timed-out turn with speech-complete; send `EventTimeout` only from awaiting states. Smallest exception: one edge. See [`FREEZE-EXCEPTION-ANALYSIS-G3-G6-G8.md`](FREEZE-EXCEPTION-ANALYSIS-G3-G6-G8.md) |
| G4 | No caller-facing behaviour for failure or silence:<br>• a failed turn ends without a word;<br>• silence moves the engine to `waiting` and later silences are ignored, with no reprompt and no polite end;<br>• a `clarify` plan is not spoken | `voice` (the pipeline speaks `respond` only); the engine's silence policy | **A product decision** on wording and behaviour. Proposed, not approved: [`G4-G5-CALLER-WORDING-PROPOSAL.md`](G4-G5-CALLER-WORDING-PROPOSAL.md) |
| G5 | The pipeline cannot speak first. There is no agent-initiated turn, so the engine's greeting plan cannot be spoken | `voice` | Designed in [`VA-5-SESSION-ORCHESTRATOR-DESIGN.md`](VA-5-SESSION-ORCHESTRATOR-DESIGN.md) (`Pipeline.Speak`); announcement wording in the proposal |
| G6 | After `EventSilence` the engine is in `waiting` and ignores the caller's next utterance (`overlap_denied`). Once told of silence, the caller is not heard | `conversation` (frozen) | Verified alternative needing no exception: never send R5; the orchestrator owns silence. Smallest exception: one line in `IsAwaiting` (untested). See the freeze analysis |
| G7 | `OutcomeTimeout` was declared but never reported. A turn reclaimed by `TurnTimeout` reached observers and metrics as `completed` | `voice` (`pipeline.go`) | **Fixed** (owner-approved): reported as `timeout` (`turn_timeout`) when the deadline cut the answer short, including a voice that gave up opening. No provider fault is recorded for it |
| G8 | After `EventFault` the engine is in `error` ("recoverable"), but no event recovers it. The next utterance is ignored, and speech-complete is refused (`error -> listening is not declared`) | `conversation` (frozen) | Verified alternative needing no exception: snapshot at each turn boundary; on a fault send R7, then call `Recover()` (no snapshot → escalation). The VA-3 tests still use the earlier candidate policy (close a failed turn with R3). See the freeze analysis |
| G9 | Turn outcomes are not ordered across turns: an interrupted turn's outcome can arrive after the next turn's | `voice` (by design of the barge-in path) | Documented. Orchestrators must use the state-change event for R4 |
| G10 | `completed (ok)` covered an answered turn and a non-respond plan alike; a recogniser or voice that died, a voice that refused or returned no audio, and media that refused the audio were all reported as `completed`. Nothing said whether the engine planned, or whether anything was spoken | `voice` (`pipeline.go`) | **Fixed** (owner-approved): `TurnReport` (optional `TurnReportObserver`) gives outcome, reason, stage, transcribed, planned, action and frames spoken; a non-respond plan is `completed (no_response)`; provider faults and unheard answers are `failed`; a turn the call's end cut short is reported (to the report only) as `cancelled`. A recogniser that reports no error of its own is still indistinguishable from silence. Also: a model that fails mid-answer is `failed` at `generate`; media too far behind to take any audio is `failed (queue_full)` at `audio_out`, not blamed on a provider. **Side effects:** a recogniser fault, a model, voice or media failure and an unheard answer now set `Pipeline.Err()` (the first fault recorded) and, for the recogniser, `ProviderFailures`. A barge-in, timeout or hang-up records none. **Limitation:** media that fails because the caller hung up before the orchestrator called `Disconnect` is reported `failed` at `audio_out`. The orchestrator must disconnect on hang-up before releasing the media leg |

## 4. What the tests prove, and what they do not

**Proven** (with deterministic test doubles: scripted audio intelligence, stand-in recogniser and synthesiser, scripted generator and governor, and the real engine with a fixed classifier):
- the engine's decisions for R1-R4, R6 (from listening), R7 and R8 (driver tests);
- that serialisation keeps concurrent delivery race-free (`-race`, in a Linux container);
- that the pipeline passes confidence through (G1);
- how each kind of turn is reported (G7, G10: `turn_timeout_test.go`, `turn_report_test.go`).

**Not proven:**
- real audio, real recognition or synthesis, or a real language model;
- latency;
- telephony;
- the conversation store;
- any production orchestrator.

## 5. The VA-1 to VA-4 scenarios (owner-approved, 2026-11-21; tests only)

| Task | File | Scenarios |
|---|---|---|
| VA-1 harness | `callflow_harness_test.go` | A greeted call, then a two-turn exchange; a barge-in, then the caller's barge-in speech answered |
| VA-2 | `callflow_silence_timeout_test.go` | Silence opens no turn; a turn timeout costs one answer, not the call; a non-respond plan ends the turn without ending the call; cancellation at each stage (listening, recognising, generating, speaking) |
| VA-3 | `callflow_failure_recovery_test.go` | Seven provider faults on the first turn (recogniser crash or invalid output; synthesiser missing, crash, refusal or hang; language model unavailable), each followed by an answered next turn; a missing recogniser ends the call |
| VA-4 | `callflow_continuity_test.go` | One conversation answering four turns without restarting (context carry-over itself is not provable through call events); the clarification loop (two clarifications, then escalation); a clarification followed by a clear request that is answered |

**Limitations:**
- Deterministic stand-ins only. No audio, model, latency or telephony.
- No scenario asserts the absence of a reprompt or of fallback speech (G4), and none asserts G3, G6 or G8 as desired behaviour.
- The engine keeps one context entry (`last_intent`), so context-window trimming and expiry are not reachable through call events.
- The race runs use a Linux container that mounts only `packages/go`. There, `providers/ollama`'s policy-document test cannot find `docs/` and fails. It passes in the normal run.
