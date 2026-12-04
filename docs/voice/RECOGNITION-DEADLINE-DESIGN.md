# Recognition deadline: design for owner confirmation (VA-8 §1)

- **Status:** **APPROVED and IMPLEMENTED** (VA-9, 2026-11-27). The owner approved D1–D4 as recommended in §7, with the additional D2 requirements recorded in §8. §1 describes recognition as it was before VA-9; §8 records what was built and where it differs from §5.
- **Scope:** `packages/go/voice` (the pipeline) and `packages/go/voicesession` (the call). No frozen module changes, and no provider is involved: every check runs on stand-ins with a fake clock.

## 1. How recognition works today (as built)

| Step | Where | What happens |
|---|---|---|
| Open | `voice/pipeline.go` `onFrame` → `beginTurn` | Phase 11D confirms a speech **onset** while the session is `listening`. The pipeline names a turn, moves to `speaking_detected` and opens a recogniser (`OpenSTT` with the session context), then moves to `transcribing` |
| Audio | `onFrame` | Every frame goes to the open recogniser (`Write`). Backpressure drops a frame; a closed stream drops a frame (STT-P2) |
| End of speech | `onFrame` | Phase 11D confirms the **endpoint**; the pipeline calls `CloseSend` (end of audio) |
| Result | `recognize` | The turn goroutine forwards partials and keeps the last final. When the recogniser **closes `Results`**, the turn runs on the final, ends as silence (no usable final) or as a recogniser fault (`Err()` non-nil, G10) |
| Hang-up | `recognize`, `stop` | The session context ends; the stream is closed; the turn reports `cancelled` |
| Turn timeout | `runTurn` | `TurnTimeout` (60 s) starts **after** the final transcript, at planning. It does not cover recognition |
| Silence | `voicesession/actor.go` `onState` | The silence timer (6 s, 2 reprompts) runs only while the session is `listening`, and is **disarmed** when an onset opens a turn |

**The gap.** Between the onset and the recogniser closing `Results`, nothing bounds the turn:
- a recogniser that accepts audio but never finishes, or
- audio the endpoint never ends (continuous background speech, music on hold, a television, a robocall that keeps talking)

holds the turn, and the caller hears nothing, until the call ends. The silence policy cannot help: it is disarmed for the whole recognition.

## 2. Why a value around 30 seconds suits call screening

- **What screening asks for.** The agent asks who is calling and why (OPEN-1). A complete answer — name, organisation, purpose, perhaps a callback number — is typically 3–15 seconds.
- **Headroom for real callers.** At a conversational 2.5–3 words per second, 30 seconds is 75–90 words, enough for a slow speaker, an elderly caller or someone dictating a number, without cutting them off in normal use.
- **The cost of being too long.** The bound is the **longest dead air** a caller can get from a hung recogniser, and the longest time a robocall or background noise can hold a paid recogniser open. 60 seconds doubles both; 30 seconds of silence is already long on a phone call.
- **The cost of being too short.** 15 seconds would cut a minority of genuine explanations, and a caller cut off mid-sentence is a worse experience than a slightly longer wait.
- **Interaction with the text bound** (see `TEXT-SIZE-POLICY.md`): 30 seconds of English is about 450–550 bytes, inside the 1,000-byte per-side bound. 30 seconds of Hindi in Devanagari is about 80 words, roughly 400 code points and about 1,200 bytes, **over** the byte bound. Whatever the deadline, the counting unit decides whether a long Hindi answer is cut before the engine sees it.

These are engineering estimates, not measurements of real callers; the value should be revisited against anonymised turn-duration metrics (never content) once calls run.

## 3. What the limit measures: total recognition time (recommended)

| Option | Measures | For | Against |
|---|---|---|---|
| **A. Total (recommended)** | Wall clock from the turn opening (onset confirmed) to the recogniser's final | Bounds the hung-recogniser case, which produces no speech at all; needs no acoustic judgement in the pipeline (Phase 11D owns acoustics and the pipeline makes none); deterministic and testable with a fake clock | Includes pauses inside the utterance and the endpoint delay (≈ 0.25–0.35 s, ADR-0011 hop 1) |
| B. Active speech | Sum of frames Phase 11D marks as speech | Fairer to a caller who pauses to think | **Never fires for a hung recogniser** (no speech, no time counted), which is the main risk; needs per-frame VAD accounting the pipeline does not do; a caller pausing would still hold the turn |

Option A is recommended. The value is the caller's whole turn, pauses included, measured on the pipeline's clock.

## 4. Behaviour at the deadline

1. **Deadline.** A timer on the pipeline clock starts when the turn opens (in `recognize`, beside the existing `ctx.Done` and `Results` cases).
2. **End the audio, keep what was heard.** At the deadline the pipeline calls `CloseSend`, exactly as the endpoint does, so the recogniser finalises what it has. Frames after it are not sent to this recogniser.
3. **Grace for the final.** The pipeline waits up to `RecognitionFinalGrace` for the recogniser to close `Results`.
   - A final arrives: the turn continues with it, recorded on the report as cut by the deadline (D2 decides what the engine is told).
   - No final: the stream is **closed** (`Close`), the turn ends `timeout` at stage `recognise`, and the session returns to `listening`.
4. **Hang-up or session end** during either phase: unchanged — the context path closes the stream and the turn reports `cancelled`.
5. **Barge-in** does not apply: the caller holds the floor during recognition.

### Cancellation of the recogniser

- `CloseSend` asks the recogniser to finish; `Close` abandons it. Both are already required by the port: `Close` is idempotent, and `Write` after `Close` returns the closed-session error (STT-P2), which the pipeline treats as a dropped frame, not a fault.
- The pipeline clears `sttOpen` before closing, as it does today, so a frame racing the close cannot fail the call.

### Late transcripts are rejected

- A recogniser stream belongs to one turn. Once the turn goroutine stops reading it (on the final, on the grace expiry, or on cancellation), **nothing reads it again**: a segment the provider delivers later on that stream reaches no observer, no event and not the engine.
- A provider that reuses one connection could deliver the late result on the **next** turn's stream instead. Since VA-8 the pipeline drops any segment stamped with another session or turn (STT-P5, `foreignSegment`), tested by `TestRace_ALateTranscriptAfterATimeoutIsNotTheNextTurnsWords`.
- Segments that arrive **during the grace** are accepted: they are the recogniser finalising the audio it was given.

### Reporting (no caller content anywhere)

| Case | TurnReport | Metric (proposed name) | Provider health |
|---|---|---|---|
| Final within grace | `completed` (as today) plus `RecognitionCut: true` | `voice_turns_recognition_cut_total` | Success |
| No final, segments seen | `timeout`, stage `recognise`, reason `recognition_timeout` (new reason code) | `voice_turn_timeouts_total{stage="recognise"}` | Not a failure: the recogniser was working, the audio did not end |
| No final, no segment at all | Same as above | Same | **Failure** reported to the router, so a hung recogniser trips its breaker and the next turn can fail over |

### How the next turn recovers

- The pipeline returns to `listening`; the session re-arms its silence timer; the next onset opens a new turn with a new recogniser, picked by the router (a tripped breaker moves to another provider).
- What the caller hears and whether the fault budget is charged are D3.

## 5. Proposed configuration (as proposed; as built in §8)

```go
// packages/go/voice — PipelineConfig
// MaxUtteranceDuration bounds one caller turn's recognition, from the onset
// to the final transcript. Zero means no deadline (today's behaviour).
MaxUtteranceDuration time.Duration
// RecognitionFinalGrace is how long the recogniser has to finalise after the
// deadline ends its audio. Zero means defaultRecognitionFinalGrace.
RecognitionFinalGrace time.Duration

// packages/go/voice/defaults.go
defaultRecognitionFinalGrace = 2 * time.Second // D4

// packages/go/voicesession — Config
// MaxUtterance is the per-turn recognition deadline the session gives its
// pipeline. Zero means defaultMaxUtterance.
MaxUtterance time.Duration
defaultMaxUtterance = 30 * time.Second // D1 — PENDING OWNER CONFIRMATION
```

- **Validation:** `MaxUtteranceDuration` is 0 or within **[5 s, 120 s]**; `RecognitionFinalGrace` within [0, 10 s]; negative values are refused (as for every other bound).
- **The `voice` package keeps the deadline off by default** (zero), so no existing user of the pipeline changes behaviour; only the session turns it on.

## 6. Acceptance criteria (all on stand-ins with a fake clock, no sleeps)

1. With the deadline unset (zero) every existing test passes unchanged.
2. A caller turn that has not ended by `MaxUtteranceDuration` gets `CloseSend` at the deadline, on the pipeline clock, ± one clock tick.
3. A final delivered within the grace runs the turn; its report says `RecognitionCut`; the engine receives the text as D2 decides.
4. No final within the grace: the stream is closed, the turn reports `timeout` / `recognise` / `recognition_timeout`, the session is `listening`, and the next onset opens a new turn that is answered.
5. A segment delivered after the grace (or after any turn end) is never forwarded to the observer, events or the engine.
6. A hung recogniser (no segment at all) is reported to the router as a failure; one that produced segments is not.
7. A hang-up during recognition or during the grace reports `cancelled` and nothing else (no timeout, no failure, no metric for a completed turn).
8. Frames written after the deadline are not sent to the recogniser and never fail the call.
9. The session counts the outcome in its summary and acts as D3 decides; nothing is logged that contains caller words.
10. Race-clean under `-race -shuffle=on`, 20 runs.

## 7. Owner decisions (approved 2026-11-27)

| # | Decision | Recommendation |
|---|---|---|
| **D1** | The value of `MaxUtterance` | **30 s** as suggested, measured as total recognition time (§3), revisited against turn-duration metrics after real calls |
| **D2** | What the engine is told about a transcript cut by the deadline | **Pass it as a complete utterance** (not `Truncated`), with the cut recorded on the report and the summary. Marking it `Truncated` makes the engine plan *ClarifyIncomplete*, which the session speaks with CL-NOISE ("Sorry, I didn't catch that. Could you say it again?") — wrong after a long answer, and it invites the caller to repeat a 30-second answer into the same cut. A purpose-written prompt ("Thank you — I've noted that…") would need new wording, which is not authorised |
| **D3** | What the caller hears, and the fault budget, when no final comes | **Speak the approved AP-1** ("Sorry, I had a problem there. Could you say that again?") and **charge the fault budget** when the recogniser produced nothing (a fault); when it produced segments but no final, also AP-1 but **no charge**. Today recognition faults are counted but not charged, so a recogniser that hangs on every turn would never end the call |
| **D4** | `RecognitionFinalGrace` | **2 s** (ADR-0011's STT hop is 120/250 ms; 2 s is generous for finalisation without being perceptible as a second dead air) |

After confirmation, implementation is one scoped commit in `voice` (deadline, grace, report, metric, reason code) and one in `voicesession` (configuration, D2/D3 handling, summary), each test-first against §6.

## 8. As implemented (VA-9)

**Configuration, as built:**

| Setting | Where | Value |
|---|---|---|
| `PipelineConfig.MaxUtteranceDuration` | `voice` | Zero means no deadline (the pipeline's own default, so no other user changes behaviour); otherwise 5 s to 120 s |
| The session's default | `voicesession` (`defaultMaxUtterance`) | **30 s** (D1), applied when the configuration leaves it zero; configurable through `Config.Pipeline.MaxUtteranceDuration` |
| `PipelineConfig.RecognitionFinalGrace` | `voice` (`defaultRecognitionFinalGrace`) | **2 s** (D4) when zero; at most 10 s |

The session needs no field of its own: the pipeline's value is the configuration, and the session supplies the 30 s default, as it already does for the text limits. Negative or out-of-range values are refused by `NewPipeline`. The deadline cannot be turned off at the session level, by design (D1); the pipeline's zero, meaning off, remains for its other users.

**Where it differs from §4 and §5:**
- **When the deadline starts.** The deadline starts when the turn's recogniser is open, just after the speech onset, and before the session is seen transcribing. Anyone who observes a turn transcribing therefore knows its deadline is running. The grace likewise starts before the recogniser is told the audio has ended.
- **One clock for both timers.** The session's silence timer now runs on the pipeline's clock (`Config.Pipeline.Clock`), like the deadline. They are separate timers and never run at once: silence counts only while the floor is the caller's and nobody is talking, and the deadline only while the caller is talking.
- **The recogniser ending early.** A recogniser that ends its results after the deadline but without a final is a timeout, like one that never finishes. Before the deadline the same ending is silence, as before.
- **A final the recogniser has already sent is kept.** This applies whether the final arrived before the deadline or within the grace. If the recogniser is slow to close its results, the turn still goes on with that final when the grace ends (D2; VA-9 review M1). Streaming vendors send finals mid-stream.
- **A failure reported after the deadline** is a recognition timeout, so the caller hears AP-1, not a failed turn that would leave them in silence. The error is still recorded (VA-9 review L1).
- **"Produced nothing"** means no words. A recogniser that sent only blank segments has failed and is charged (VA-9 review L2).

**Reporting (codes and counts only; no caller words anywhere):**

| Case | TurnReport | Session summary | Metric | Caller hears |
|---|---|---|---|---|
| A final by the end of the grace (results closed or not) | `completed`, `RecognitionCut: true` | `RecognitionCuts` | `voice_recognition_deadlines_total{reason="recognition_cut"}` | The answer |
| No final, words heard (also when the recogniser reports a failure after the deadline) | `timeout`, stage `recognise`, `recognition_timeout` | `RecognitionTimeouts` | `{reason="recognition_timeout"}` | AP-1; **not charged** |
| No final, no words at all | `timeout`, stage `recognise`, `recognition_no_result` | `RecognitionTimeouts`, `RecognitionNoResults` | `{reason="recognition_no_result"}`, plus `voice_provider_failures_total` and a router failure report | AP-1 and **charged** to the fault budget; beyond it, AP-END and the end of the call |
| Hang-up or cancellation | `cancelled` | — | — | Nothing; never charged |

**D2: a cut transcript, and the risk it carries.**
- The words the recogniser heard reach the engine exactly as heard. They are passed as complete (not `Truncated`), held to `MaxTranscriptChars`, and nothing is ever appended. The cut is recorded on the turn report, on the summary and on the metric.
- **Risk:** a caller cut off at 30 s may not have finished. The engine plans on what was said, so the agent can answer part of a request, or a request whose qualifying clause never arrived (for example, "please don't call me again unless…"). This is the accepted trade-off against asking a caller to repeat a 30-second answer into the same cut (§7, D2). It should be watched through `RecognitionCuts` once real calls run.

**Acceptance criteria (§6) and their tests:**

| # | Test |
|---|---|
| 1 | The whole `voice` suite passes with no deadline configured |
| 2, 8 | `voice/deadline_test.go` `TestDeadline_EndsTheCallersAudioAtTheDeadline`: not at 29.999 s, then at 30 s; later frames reach no recogniser, open no turn and do not fail the call |
| 3 | `TestDeadline_AFinalWithinTheGraceRunsTheTurnAsComplete`, `TestDeadline_ACutTranscriptStaysWithinItsBound`; `voicesession` `TestDeadlineCall_ACutTurnIsAnsweredOnWhatWasHeard` |
| 4, 5 | `TestDeadline_NoFinalInTheGraceIsATimeoutAndTheNextTurnIsAnswered` (the grace is exact; partials within it are accepted; late results are rejected; the next turn is answered); `TestDeadline_ARecogniserEndingWithoutAFinalAfterTheDeadlineIsATimeout` |
| 6 | `TestDeadline_ARecogniserThatProducedNothingHasFailed` |
| 7 | `TestDeadline_AHangUpIsOnlyAHangUp`; `TestDeadlineCall_AHangUpIsNeverCharged` |
| 9 | `TestDeadlineCall_NothingRecognisedIsAP1AndCharged`, `…_RepeatedNothingEndsTheCallOnTheBudget`, `…_ARecogniserHearingTheCallerIsNotCharged` |
| 10 | `-race -shuffle=on`, repeated (see the VA-9 report) |
| Review | `TestDeadline_AFinalSentBeforeASlowCloseIsStillAnswered`, `TestDeadline_AFailureAfterTheDeadlineIsATimeout`, `TestDeadline_BlankSegmentsAreNotWords`; the deadline and the grace are each shown still pending a millisecond before they fire (`stillPending`) |
| Also | `TestDeadline_ARecogniserIgnoringCancellationIsReleased`, `TestDeadline_ATurnEndingInTimeIsNotCut`, `TestDeadline_TheConfigurationIsValidated`, `TestDeadlineCall_SilenceAndRecognitionAreSeparateTimers`, `TestDeadlineCall_TheDeadlineIsConfigurable` |

**Resources.** At the end of the grace the pipeline closes the stream and stops reading it. A provider that ignores the close cannot hold the turn, the call or any pipeline goroutine. It can only leak its own goroutine, which the port's `Close` contract forbids.
