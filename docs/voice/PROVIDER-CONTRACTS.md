# Provider contracts for STT, LLM and TTS (VA-7)

- **Status:** DEFINED for local, provider-neutral preparation, 2026-11-21 (owner authorisation VA-7).
  - **No provider is selected or active:** OD-17 (speech models) and OD-5 (voice) are deferred, and paid inference is not authorised.
  - Every check below runs against deterministic stand-ins only. No model is downloaded and no external service is called.
- **What this document adds:**
  - The ports themselves are frozen (`packages/go/speech`, `packages/go/runtime`), and their documentation is the first source of truth.
  - This document states, as numbered requirements, what the **voice pipeline additionally relies on** when it drives a provider (the "integration profile").
  - It also states the pipeline's own guarantees towards the caller and the conversation engine.
- **Executable form:**
  - Port-level and integration-profile checks: `packages/go/providerconformance` (`RunSTT`, `RunTTS`, `RunLLM`; `RunSTTIntegration`, `RunTTSIntegration`). Each check quotes the sentence it enforces.
  - Pipeline guarantees: tests in `packages/go/voice`.
  - The whole chain: end-to-end tests in `packages/go/voicesession`.

## 1. Speech to text (`speech.STTProvider`, `speech.STTStream`)

**From the port (frozen), already checked:**
- `Write` must not block; under pressure it returns `ErrBackpressure`.
- `Results` closes when the stream ends.
- `CloseSend` ends the audio, and finals may still arrive.
- `Close` is idempotent.

**Added from the port's own documentation (VA-7 checks):**

| ID | Requirement | Source |
|---|---|---|
| STT-1 | Every segment is valid: confidence in 0..1 or `ConfidenceUnknown`, `EndTime` not before `StartTime`, identifiers valid | `TranscriptSegment` / `Validate` |
| STT-2 | `Sequence` is strictly increasing within a turn, partials and final alike | `TranscriptSegment.Sequence`: "Monotonic per turn" |

**Integration profile (what the pipeline relies on):**

| ID | Requirement | Why |
|---|---|---|
| STT-P1 | `OpenSTT` returns promptly when its context is already cancelled | The session's end reaches an opening recogniser only through the context. The pipeline closes open streams itself, so it does not rely on a provider closing `Results` on cancellation |
| STT-P2 | `Write` after `Close` returns `ErrSpeechSessionClosed` (or `ErrSTTCancelled`), and does not block | The pipeline drops a frame that reaches a stream closed during turn teardown; **any other error fails the whole call** (`pipeline.go`, `onFrame`) |
| STT-P3 | If the stream has an `Err() error` method, it returns nil after a normal end | The pipeline reports a non-nil `Err` after an empty result as a recogniser fault (G10) |
| STT-P4 | A provider that knows its confidence reports it; one that does not reports `ConfidenceUnknown`, never 0 | 0 tells the engine the words are noise (G1); unknown is mapped deliberately (`voice/confidence.go`). **Documentation only:** no stand-in can show whether a provider *knows* its confidence, so this is checked at adapter review, not by the suite |
| STT-P5 | Every segment is stamped with the `Session` and `Turn` of the `STTConfig` its stream was opened with | A provider that reuses one connection can deliver a timed-out turn's late result on the next turn's stream. The pipeline drops a segment stamped for another session or turn, so it can never become the next caller's words (VA-8 hardening). Every adapter in the repository stamps from its config today; the integration suite is not yet run against real adapters, so STT-P5 is also an **adapter-review item** |

**What the pipeline does with recognition (tested in `voice`):**
- **Final transcript:** only the last final is used.
- **Bounds:** the transcript is bounded to `MaxTranscriptChars`. A longer one is cut on a character boundary and recorded on the turn report (`TranscriptCut`).
  - It is **not** marked `Truncated` to the engine. That flag means the caller was cut off mid-thought, and the engine answers it by asking them to repeat (found by the VA-7 end-to-end test).
- **Untrusted characters** (`voice/safety.go`, `cleanText`), before the engine or the model sees the text:
  - control characters and the line and paragraph separators U+2028/U+2029 become spaces;
  - every invisible format character (Unicode category Cf) is removed: the bidirectional controls that could spoof a later display (including U+061C), zero-width spaces, the byte-order mark, the soft hyphen, and the tag characters U+E0000–U+E007F that can smuggle hidden text into a model's input;
  - the zero-width non-joiner and joiner (U+200C/U+200D) are **kept**, because Indic scripts need them.
- **Bounds count characters:** `MaxTranscriptChars` and `MaxResponseChars`, like the context window, count Unicode code points (owner decision D5, VA-9). Bytes, which gave a Hindi caller about a quarter of an English caller's room, are no longer a user-facing limit. The session counts each cut transcript (`Summary.TranscriptCuts`).
- **The recognition deadline** (VA-9, D1–D4; `RECOGNITION-DEADLINE-DESIGN.md` §8). A caller turn is bounded at 30 s from its recogniser opening. At the deadline the caller's audio ends; the recogniser has a 2 s grace to finalise, and is then closed and never read again.
  - A final in the grace is answered as complete, recorded as `RecognitionCut`.
  - No final is a timeout at recognition, followed by AP-1. It is charged to the fault budget only when the recogniser produced nothing.
- **Cuts keep characters whole** (`voice.ClipText`, VA-8). A cut never splits a Devanagari syllable or any other user-perceived character. It never comes before a vowel sign or other mark, a joiner or an emoji modifier, and never after a ZWJ. It never comes between a virama and the consonant it joins, which applies to the six scripts Unicode 15.1 joins so; a word ending in a virama ends there. The cut counts code points (D5).
- **Confidence:** passed to the engine; unknown confidence is mapped to 1.0 (G1).
- **A recogniser that reports a failure:** a failed turn, not silence (G10).
- **Provider health:** a successful recognition is reported to the router's circuit breaker. Recovery on the next turn comes from the router.

## 2. Language model (`runtime.Provider`; the pipeline's `voice.Generator`)

**From the port (frozen), already checked:**
- `Generate` returns promptly.
- The stream ends with `io.EOF`.
- Cancelling the context makes `Recv` return within the 20 ms barge-in budget.
- `Probe` respects its deadline.
- `Generate` after `Close` returns `ErrClosed`.
- Concurrent use is safe.

**The typed request the pipeline sends** (`runtime.GenerateSpec`):

| Field | Set from | Notes |
|---|---|---|
| `System` | `PipelineConfig.System` only | **Never** contains caller content |
| `Messages` | The `History` port (earlier exchanges, oldest first), then one `user` message holding the caller's current utterance | Caller words appear **only** in `user` messages; earlier agent answers only in `assistant` messages. The window is bounded (6 exchanges, 4,000 characters, 1,000 per side) |
| `MaxOutputTokens` | `PipelineConfig.MaxOutputTokens` | Required |
| `Tier` | `PipelineConfig.Tier` | Required |

**The response, and its validation (tested in `voice`):**

| ID | Guarantee |
|---|---|
| LLM-G1 | Only text chunks are spoken; reasoning ("thinking") chunks never reach the caller (the speech sink refuses them, INV-AI-10) |
| LLM-G2 | Control characters are removed before synthesis |
| LLM-G3 | The answer is bounded to `MaxResponseChars`. At the bound the caller hears every sentence the text completed and **not the fragment** after it; a period at the cut is decided by the character that followed it, so "Rs 1234." cut from "Rs 1234.56" is a fragment. The model is stopped and the turn is reported `completed (response_too_long)`. An answer that fits exactly, or with only whitespace beyond the bound, is `completed (ok)`. If no sentence was complete by the bound, the cut text is spoken rather than nothing (the default 1,000-byte bound is above the chunker's 240-character forced break, so this needs a custom smaller bound) |
| LLM-G4 | **Model output never steers the call.** It is only ever spoken. It is never parsed for commands and never sent to the engine as an event. The engine's plan is made before generation starts and is not revisited. Text such as "END CALL" or "transfer me" in an answer changes nothing (tested end to end) |
| LLM-G5 | An empty answer is a failed turn (`invalid_output`); a model failing mid-answer is a failed turn at `generate` (G10) |

**Timeout, cancellation and retry:**
- **Turn timeout:** the whole turn is bounded by `TurnTimeout` (G7). A barge-in aborts generation through the runtime dispatcher (20 ms budget).
- **A stalled model** ends in whichever comes first: the dispatcher's `MaxChunkGap` (default 2 s) makes it a model failure, counted as a fault; `TurnTimeout` (default 60 s) makes it a timeout. With the defaults it is a fault.
  - Both paths are tested end to end. `voicesession/stall_e2e_test.go` keeps the **default** gap on a fake clock (VA-8): nothing at 1.999 s, then at 2 s the model's stream is closed. The turn is a fault charged to the budget. The completed sentence is heard and the fragment never is, and the half answer is neither kept as context nor counted answered. AP-1 and recovery follow within the budget; AP-END and the end of the call follow beyond it. The VA-7 case with the gap disabled tests the timeout path.
  - **Where behaviour and contract differ (for the owner):**
    - The caller hears the first sentence of an answer, then AP-1: "Sorry, I had a problem there. Could you say that again?" That asks the caller to repeat the question even though the agent stopped mid-answer. It is accurate but not ideal; better wording would need approval.
    - The gap also bounds the time to the **first** token. A model slower than 2 s to start (a cold local model loading) is a fault, not a slow answer. ADR-0011's LLM budget is 250/550 ms, so 2 s is generous for a warm model; first-load latency must be measured when a model is chosen.
- **Retry:** `GenerateRetries` (default 0 in `voice`; 1 in `voicesession`).
  - Only a generation that **failed to start because the model was unavailable** (`runtime.ErrProviderUnavailable`) is retried, after `GenerateRetryBackoff`, while the turn is live. The runtime has already applied its own classified retry, failover and breaker; this is one more attempt at the call level.
  - Nothing else is retried: a credential failure (`KindAuth`, which the runtime also counts as unavailable), an invariant violation, a shedding or closed runtime, an unknown error, or a cancelled turn would fail the same way again.
  - It is never retried once any text has been produced: a retry then would repeat words the caller already heard. A failure mid-answer is not retried.
  - **Generator contract:** a `Generate` that returns an error must not have written to or closed the sinks it was given, because the retry reuses them. The runtime's kernel behaves so; a new `Generator` must too.

## 3. Text to speech (`speech.TTSProvider`, `speech.TTSStream`)

**From the port (frozen), already checked:**
- Text yields audio, and `Audio` closes after `CloseSend` and after `Close`.
- Frames are owned by the receiver.
- `Close` is idempotent.

**Integration profile:**

| ID | Requirement | Why |
|---|---|---|
| TTS-P1 | Every frame is in the configured `Format` | The pipeline and the carrier are fixed to one format per call |
| TTS-P2 | `Synthesize` returns promptly: success, `ErrBackpressure` when busy, or an error; it never blocks indefinitely | A speech (`Speak`) retries a busy clause; an answer's sink must not stall the model's stream |
| TTS-P3 | `Synthesize` after `Close` returns `ErrSpeechSessionClosed` (or `ErrTTSCancelled`) | The pipeline treats it as the stream being closed under it (a barge-in, the deadline, the end of the call), never as a voice fault (G10, VA-5a) |
| TTS-P4 | `OpenTTS` returns promptly when its context is already cancelled | A barge-in or hang-up while the voice opens ends the speech at once (VA-5a review) |
| TTS-P5 | If the stream has an `Err() error` method, it returns nil after a normal end | A non-nil `Err` makes the turn `failed` (G10) |

**What the pipeline does with synthesis (tested in `voice` and `voicesession`):**
- **Streaming:** frames stream to the carrier as they arrive, guarded by the generation and turn context, so no stale frame is delivered after a barge-in.
- **Completion:** reported per answer (`TurnReport`) and per speech (`SpeakReport`).
- **Partial delivery:**
  - Media backpressure on every frame: `failed (queue_full)`.
  - Partly delivered speech is never `completed`.
  - A busy voice never loses a clause of a speech.
- **Non-interruptible system speech:** refuses barge-in until it has been heard in full (VA-5a).

## 4. Latency budgets (ADR-0011)

| Hop | p50 / p95 (ms) | Where it runs under ADR-0041 (proposed) |
|---|---|---|
| 1 Endpointing | 250 / 350 | Orchestrator (audio intelligence) |
| 2, 10 Carrier ↔ gateway | 25 / 60 | `telephony-gateway`, relayed to `media-relay` |
| 3, 9 Relay ingress, egress | 15 / 35 | `media-relay` |
| 4 STT | 120 / 250 | Provider behind the STT port |
| 5 Orchestration | 20 / 60 | Orchestrator (engine plan, gate), largely overlapped |
| 6 LLM | 250 / 550 | Provider behind the runtime port |
| 7 Sentence segmentation (first speakable clause) | 15 / 40 | Orchestrator (the `speech` chunker) |
| 8 TTS | 90 / 180 | Provider behind the TTS port |
| 11 Playback jitter buffer | 60 / 100 | The caller's carrier and device (not ours; budgeted, not optimisable) |

- **End to end:** p50 ≤ 900 ms, p95 ≤ 1,500 ms, p99 ≤ 2,500 ms.
- **Barge-in:** 20 ms from detection to the output stopping.
- **Overlap rules:** recognition runs during endpointing; synthesis starts on the first complete clause while the model is still generating (§5.3, §12).
- **Local evidence:** only barge-in **orchestration** latency is measured locally, with stand-in providers: detection to the controller returning (`TestBargeIn_MeasuresOrchestrationLatency`), below clock resolution. **The 20 ms end-to-end barge-in budget has not been measured,** since it runs from VAD detection to the outbound frames stopping and includes real detection, `media-relay` and the carrier leg. **No provider latency has been measured**, because no provider is active. These are budgets, not results.

## 5. What the contract found (VA-7)

- **The local adapters broke STT-P2 and TTS-P3, and the break mattered.**
  - `whispercpp`, `whispercli` and `piper` returned their own `ErrClosed`, which did not match the port's `ErrSpeechSessionClosed`.
  - With the real local recogniser, a frame reaching a stream closed during turn teardown (a known race) would have ended the whole call.
  - **Fixed:** each `ErrClosed` now also matches `ErrSpeechSessionClosed`, and still matches itself. The pipeline also accepts the port's own `ErrSTTCancelled` and `ErrTTSCancelled`.
- **The speech module's own fakes** (frozen) do not close `Results` or `Audio` when their context ends. The pipeline does not rely on that: it closes streams itself, which is why STT-P1 and TTS-P4 require only a prompt open.
- **Every integration check bites:** each is run against a provider built to break it (`providerconformance_test.go`), except STT-P4 (documentation only).
- **The local adapters cannot run the suites here:** `whispercpp`, `whispercli` and `piper` need their binaries and models, which this work may not download. Their closed-stream sentinels are checked by unit tests in each adapter package; the full profile runs when OD-17 provides a model.

### Independent review (VA-7) and what changed

- **Retry** only an unavailable model, never a refused request or a cancelled turn (was: any error).
- **At the bound,** drop the unterminated tail instead of speaking it (was: "...sentence one. P").
- **An answer exactly at the bound** is complete (was: reported `response_too_long`).
- **Invisible and bidirectional characters** are removed (was: control characters only).
- **A recogniser that cannot open because the call has ended** is not charged as a provider failure.
- **The cut transcript** is counted on the session summary, and every fault case in the end-to-end test asserts its fault and timeout counts. A model that stalls mid-answer is now a tested case (a timeout, then recovery).
- **Re-review of the fixes** (no High findings):
  - A period at the cut is decided by the character that followed, not by a flush that treats the cut as the end of the text.
  - A credential failure is not retried.
  - Every invisible format character is removed, not a list.
  - A bounded answer is never silent.
  - Whitespace beyond the bound is not a cut.
  - The stall path is documented as above.

### Known gaps, not fixed here

- **Closed by VA-9:** the recognition deadline (D1–D4) and one text policy (D5), with cuts never refusals (D6). See `RECOGNITION-DEADLINE-DESIGN.md` §8 and `TEXT-SIZE-POLICY.md` §7.
- **Closed by VA-10:** the process reader dropped a child's last lines when the child exited first (a recogniser's transcript; 46 in 1,000 loaded runs), fixed in `voice/providers/process`; the session applies `voice.Config` as its text ceiling through `Config.TextCeiling`; the metrics are `OBSERVABILITY.md`.
- **Open (service wiring), narrowed by VA-10:** `voice.Config`'s limits are an outer ceiling only once a service builds pipelines from it and calls `Config.ApplyTextCeiling`. No such service exists yet. Today the session's own 1,000 per side is below the ceiling.

### Closed by VA-8 (deterministic tests, `voice/races_va8_test.go`)

- **A barge-in during the retry wait** ends the turn as interrupted and the model is not asked again for it (the wait is an hour; only the barge-in can end it).
- **A hang-up while recognition opens,** in both orders (the open abandoned, or completing just after), reports only the cancellation. *Defect fixed:* the failed open used to be recorded as the pipeline's fault (`Err`: "provider unavailable").
- **Recognition completing as the call is cancelled,** in both orders, reaches neither the model nor the voice, and reports only the cancellation.
- **A late result after a timeout,** delivered on the next turn's stream, is not the next caller's words (STT-P5, hardening). The pipeline used to accept it; no adapter in the repository mis-stamps today.

## 6. What remains provider-specific (and blocked)

| Area | Gap | Blocked by |
|---|---|---|
| STT | Real adapter conformance (the local `whispercpp` adapter needs a model; a vendor adapter, e.g. Google STT, needs credentials and residency); real confidence calibration; language coverage for the six chosen languages | OD-17 |
| LLM | A real model behind the runtime port; the system prompt; output quality and safety evaluation; cost | The LLM category and paid inference |
| TTS | A voice (OD-5); real latency; per-language voices | OD-17, then OD-5 |
| All | Measured latency against §4; vendor agreements for any cross-border processing (ADR-0012 §5.4) | The above, plus legal |
