# Voice observability: metrics for staging readiness (VA-10c)

- **Status:** IMPLEMENTED in code and tested on stand-ins, 2026-11-27. Not exposed anywhere yet: exposure is the host's (`platform.Service.SetMetricsHandler`), which waits for ADR-0041 (`SESSION-SERVICE-DESIGN.md`).
- **No real-provider number exists.** Every latency below is a **measurement the code will take**; the only values in this document are ADR-0011's **budgets**, marked as such. Nothing will be reported as a provider's performance until OD-17, OD-5 and the LLM category are approved and a provider has been measured.

## 1. Privacy rules (enforced by tests)

- **No caller words or audio anywhere.** Not in metrics, logs or events:
  - events carry lengths and codes (`CharCount`, never text);
  - turn reports and the session summary carry codes and counts;
  - nothing in `voice` or `voicesession` logs caller content.
- **No caller identity in labels.**
  - Label names are an allow-list: `provider`, `kind`, `outcome`, `reason`, `from`, `to`, `stage` and `tier` (`voice/metrics_test.go`). Session, call and caller ids, phone numbers and text can never be labels.
  - `voicesession`'s labels are its own declared codes (`TestMetrics_EveryLabelIsADeclaredCode`).
- **Bounded cardinality.** Every label value is either a declared code or a configured provider id. The vocabulary is capped by test: at most 96 values in `voice`, and at most 20 in `voicesession`.

## 2. The signals (ten from VA-10, two from VA-10.1, one from VA-10.2)

| Signal | Metric | Type, unit | Labels (values) | Recorded when |
|---|---|---|---|---|
| Recognition duration | `voice_recognition_seconds` | histogram, seconds; buckets 0.5, 1, 2, 5, 10, 15, 20, **30**, **32**, 45, 60, 120 | `reason`: `ok`, `recognition_cut`, `recognition_timeout`, `recognition_no_result`, `empty_transcript`, `crashed`, `cancelled` (the call ended during recognition) | Every caller turn's recognition ends, however it ends, measured from the recogniser opening on the pipeline clock |
| Recognition timeouts | `voice_recognition_deadlines_total` | counter | `reason`: `recognition_cut`, `recognition_timeout`, `recognition_no_result` | The deadline cuts a turn, or the turn ends without a final |
| Grace expiries | `voice_recognition_grace_expiries_total` | counter | — | A recogniser is abandoned, still unfinished, at the end of its 2 s grace |
| Transcript truncation | `voice_transcripts_cut_total` | counter | — | A transcript is cut to `MaxTranscriptChars` (cuts by the deadline are `recognition_cut` above) |
| Silence reprompts | `voicesession_silence_reprompts_total` | counter | — | SIL-1 or SIL-2 is said |
| Provider faults | `voice_provider_failures_total` | counter | `provider` (configured id), `kind` (`stt`, `tts`), `reason` (declared codes) | A recogniser or voice fails to start, crashes, or (a recogniser) produces nothing by its deadline. **Model failures are not counted here:** they appear as failed turns (`voice_turns_completed_total{outcome="failed"}`), as charged faults below, and in the runtime dispatcher's own stream metrics. The `model` kind is declared but unused |
| ″ charged to the call | `voicesession_charged_faults_total` | counter | `kind`: `turn`, `timeout`, `lost_turn`, `recognition_no_result` | A failure that counts against the call's fault budget |
| Model first-token latency | `voice_model_first_token_seconds` | histogram, seconds; buckets include 0.25 and 0.55 (ADR-0011 hop 6) | `tier`: `fast`, `balanced`, `deep` (the only tiers a pipeline accepts) | An answer's model stream delivers its first text (the runtime's `TimeToFirstToken`) |
| TTS first-frame latency | `voice_tts_first_audio_seconds` | histogram, seconds | `provider` (configured voice id) | An answer's first audio frame is accepted by the media sink, measured from the first clause handed to the voice. **Answers only:** the session's own speech is `voice_speech_first_audio_seconds` (below) |
| Barge-in stop latency | `voice_barge_in_cancel_seconds` | histogram, seconds; buckets include **0.02** (ADR-0004) | — | An interruption is carried out: from the detection reaching the pipeline to the floor back with the caller, the generation invalidated (stale audio blocked from that instant) and the model's and the voice's aborts **requested** (not awaited) |
| Call termination reason | `voicesession_calls_ended_total` | counter | `reason`: `call_ended`, `cancelled`, `crashed`, `no_approved_announcement`, `announcement_failed`, `inactivity`, `conversation_ended`, `escalated`, `transferred`, `fault_budget`, `pipeline_stopped` | A call ends, once |
| Session speech first frame (VA-10.1) | `voice_speech_first_audio_seconds` | histogram, seconds; buckets 0.05–60 | `provider` (configured voice id), `outcome` (`completed`, `interrupted`, `failed`, `timeout`, `cancelled`) | Once per session speech (the announcement, prompts) that delivered a frame, at its end; see §2a |
| Caller-perceived response latency (VA-10.1) | `voice_response_latency_seconds` | histogram, seconds; buckets 0.25, 0.5, **0.9**, **1.5**, **2.5**, 5, 10, 30 (ADR-0011's end-to-end p50/p95/p99) | `kind`: `answer`, `prompt` | The first frame of the response to a caller turn; see §2b |
| Recognition latency (VA-10.2) | `voice_recognition_latency_seconds` | histogram, seconds; buckets 0.05, **0.12**, **0.25**, 0.5, 1, 2, 5, 10 (ADR-0011 hop 4's p50/p95) | `reason`: `ok`, `recognition_cut` | A caller turn takes its final transcript; see §2c |

Also available: `voicesession_calls_started_total`, `voice_stt_first_partial_seconds`, `voice_stt_final_seconds`, `voice_turns_completed_total{outcome}`, `voice_sessions_closed_total{reason}` (the pipeline's view of the end), and the flow-control counters.

**Measured from where.** The recognition and TTS timings use the pipeline's clock: real time in a service, a fake clock in tests (where the recognition values are exact). First-token latency is the runtime dispatcher's own measurement.

## 2a. Session speech's first frame: exact boundaries

- **Start:** the speech takes the floor (`Pipeline.SpeakTurn`, on the pipeline clock), before its voice is opened.
- **End:** the first frame of that speech the media sink **accepted**: actual delivery, not the synthesis request and not the end of synthesis.
- **Recorded:** once, when the speech ends, labelled with how it ended. Only `outcome="completed"` is a speech heard in full. A speech interrupted, failed or cancelled **after** its first frame still records that frame, under its outcome.
- **Not recorded:** a speech that delivered no frame at all, whether the voice could not open, produced nothing, or the call ended first. Tested in `voice/latency_test.go`.
- **Answers** are not session speech: their first frame is `voice_tts_first_audio_seconds`, which runs from the first clause handed to the voice.

## 2b. Caller-perceived response latency: exact boundaries

- **Start:** the caller turn's end of speech. This is the first of:
  - Phase 11D confirming the endpoint (`onFrame`);
  - the recognition deadline, when no endpoint was confirmed before it (usually a caller still talking; possibly one who went quiet without the endpoint being confirmed).

  A turn whose recogniser finished before either has **no start**, and nothing is recorded for it, rather than a guess.
- **End:** the first frame the media sink accepted of the response to that turn, either:
  - `kind="answer"`: the model's answer for that turn; or
  - `kind="prompt"`: session speech marked as a response (`SpeakRequest.Response`). The session marks only the apology (AP-1), the noise clarification (CL-NOISE) and the fault-end (AP-END). The announcement, the opening, silence prompts and goodbyes are its own initiative and never end it.
- **What it covers:** finalising recognition, the engine's plan, the model, synthesis and the first frame reaching the media sink, in this process.
- **One start, at most one measurement.**
  - The response that uses a start consumes it, so a later response is never measured from the same start.
  - A new caller turn clears it, so a stale start never measures a later turn.
  - A response that delivers no frame (failed, cancelled, hung up, empty) records nothing and leaves the start for the response that does follow, such as the apology after a failed answer, which is what the caller actually waited for.
  - Durations below zero are discarded.
- **Limitations:**
  - It is measured **inside this process**: from the end-of-speech decision to the frame handed to the media sink. It does **not** include the carrier and network on either side, the jitter buffers, or the caller's device (ADR-0011 hops 2, 3, 9, 10, 11), nor the endpointing delay before the endpoint is confirmed (hop 1).
  - With stand-in providers, as now, its values measure the stand-ins and the machine, never a provider or a real call.

## 2c. Recognition latency: exact boundaries

- **Start:** the same end of speech as §2b. That is the endpoint confirmed, or the recognition deadline when no endpoint was confirmed first, recorded for the recogniser's own turn. It is **read, not consumed**: the response latency still needs it.
- **End:** the arrival, on the pipeline clock, of the final transcript the turn uses, stamped as the pipeline reads it and before it is forwarded to the observer or published, so neither is counted. That is the last final the recogniser delivered for its own turn; a late result stamped for an older turn is dropped (STT-P5) and is never the end. The recogniser closing its results afterwards is not part of it.
- **Recorded:** once per turn, when the turn takes its final, labelled:
  - `reason="ok"`: a final in the normal way;
  - `reason="recognition_cut"`: the deadline cut off a caller still talking, and the final came within the grace.
- **Not recorded:**
  - **no end of speech:** a recogniser that finished before any end was confirmed;
  - **no final:** a timeout at the end of the grace, a recogniser failure, a cancellation or a hang-up;
  - **a final that arrived at or before the end of speech,** which has no positive duration. A streaming recogniser can finalise before the endpoint is confirmed; such turns are absent from this histogram rather than recorded as zero.

  Every one of these outcomes is still counted, by reason, in `voice_recognition_seconds`.
- **How it differs from §2b:** this is the recogniser's share of the caller's wait. §2b is all of it, to the first response frame: recognition, the plan, the model, synthesis and delivery.
- **Tests:** `voice/recognition_latency_test.go`, fake clock, exact durations:
  - normal (0.3 s) and delayed (1.2 s) finals;
  - a final in the grace, and no final in the grace;
  - a failing recogniser, and a hang-up;
  - a late result from an older turn;
  - two finals in one turn;
  - consecutive turns;
  - a final before, and exactly at, the end of speech.

## 3. Aggregation

- **Rates:** counters as rates over 5 min for alerting, 1 h for dashboards. Ratios are per turn (`voice_turns_started_total`) or per call (`voicesession_calls_started_total`).
- **Latency:** histogram quantiles (p50, p95, p99) over 5 min, by `tier` or `provider`. Never averaged across providers.
- **Recognition outcome mix:** `rate(voice_recognition_seconds_count[1h])` by `reason`, as a share of all recognitions.

## 4. Budgets versus measurements

| Hop | Budget p50 / p95 (ADR-0011) | Measured by | Measured value |
|---|---|---|---|
| STT final (hop 4) | 120 / 250 ms | `voice_recognition_latency_seconds` (end of speech to final, §2c); also `voice_stt_final_seconds` (from the recogniser opening, so it includes the caller's speech) | **None: no provider is active**. Stand-ins only, in tests |
| Model first token (hop 6) | 250 / 550 ms | `voice_model_first_token_seconds` | **None** |
| TTS first audio (hop 8) | 90 / 180 ms | `voice_tts_first_audio_seconds` | **None** |
| Barge-in stop | 20 ms | `voice_barge_in_cancel_seconds` | Stand-ins only, in tests; not a provider measurement |
| Caller-perceived response (in process) | End to end p50 900 ms, p95 1,500 ms, p99 2,500 ms (ADR-0011; those include the carrier, network and device, which this does not) | `voice_response_latency_seconds` | Stand-ins only, in tests (exact durations on a fake clock); **no real measurement** |
| Session speech first frame | No budget defined | `voice_speech_first_audio_seconds` | Stand-ins only, in tests |
| Recognition deadline | 30 s + 2 s grace (configured, D1/D4) | `voice_recognition_seconds` | Configuration, not a budget |

`voice_stt_final_seconds` runs from the recogniser opening, so it measures the caller's speaking time plus recognition. ADR-0011's hop 4 is the recognition after the end of speech, which `voice_recognition_latency_seconds` (VA-10.2) measures. It still excludes the endpointing delay before the end of speech is confirmed (hop 1).

## 5. Alert recommendations for staging (starting thresholds; revisit after measurement)

Two rows were added in VA-10.1. **Caller wait:** `voice_response_latency_seconds` p95 above 1.5 s for 15 min warns (ADR-0011's end-to-end p95, before network and device, so the real wait is longer). **Session speech slow:** `voice_speech_first_audio_seconds{outcome="completed"}` p95 above 1 s for 15 min warns. It covers all of the session's own speech (the announcement, the opening, apologies, silence prompts); the caller hears nothing until it plays.

| Alert | Condition | Severity | Likely cause |
|---|---|---|---|
| Recogniser producing nothing | `recognition_no_result` over 5% of recognitions for 15 min | Page | A hung or broken recogniser; the router should already be failing over |
| Recognisers slow to finalise | Grace expiries over 2% of recognitions for 15 min | Warn | Finalisation slower than 2 s; check before raising the grace |
| Callers cut off | `recognition_cut` over 5% of recognitions for 1 h | Warn | The 30 s deadline too short for real callers, or noise never endpointed |
| Transcripts cut | Cuts over 1% of turns for 1 h | Info | Long utterances; with D5 this should be rare |
| Silence reprompts | More than 0.5 per call for 1 h | Warn | VAD or endpointing missing speech, or the opening prompt unclear |
| Provider failures | `stt` or `tts` failures above 1% of calls for 5 min; for the model, `voice_turns_completed_total{outcome="failed"}` above 1% of turns, read with the runtime's stream metrics | Page | A provider down |
| Model latency | First token p95 above 550 ms for 15 min | Warn; **page above 2 s** (the dispatcher's stall gap) | A model slower than budget; above 2 s answers fail as stalls |
| Voice latency | First frame p95 above 180 ms for 15 min | Warn | A voice slower than budget |
| Barge-in | Stop p95 above 20 ms for 15 min | Warn | The caller keeps hearing the agent after interrupting |
| Calls ending badly | `fault_budget`, `pipeline_stopped` or `crashed` over 1% of calls for 15 min | Page | Repeated faults ending calls |

## 6. Not measured, by decision

- **The network and device parts of the caller's wait** (ADR-0011 hops 1–3 and 9–11). They are outside this process; `voice_response_latency_seconds` covers what is inside it (§2b).
- **Per-call or per-caller series.** These are never measured: identity is not a label.
