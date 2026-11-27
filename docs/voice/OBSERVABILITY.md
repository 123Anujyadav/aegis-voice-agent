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

## 2. The ten signals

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
| TTS first-frame latency | `voice_tts_first_audio_seconds` | histogram, seconds | `provider` (configured voice id) | An answer's first audio frame is accepted by the media sink, measured from the first clause handed to the voice. **Answers only:** the session's own speech (announcement, prompts) is not measured yet |
| Barge-in stop latency | `voice_barge_in_cancel_seconds` | histogram, seconds; buckets include **0.02** (ADR-0004) | — | An interruption is carried out: from the detection reaching the pipeline to the floor back with the caller, the generation invalidated (stale audio blocked from that instant) and the model's and the voice's aborts **requested** (not awaited) |
| Call termination reason | `voicesession_calls_ended_total` | counter | `reason`: `call_ended`, `cancelled`, `crashed`, `no_approved_announcement`, `announcement_failed`, `inactivity`, `conversation_ended`, `escalated`, `transferred`, `fault_budget`, `pipeline_stopped` | A call ends, once |

Also available: `voicesession_calls_started_total`, `voice_stt_first_partial_seconds`, `voice_stt_final_seconds`, `voice_turns_completed_total{outcome}`, `voice_sessions_closed_total{reason}` (the pipeline's view of the end), and the flow-control counters.

**Measured from where.** The recognition and TTS timings use the pipeline's clock: real time in a service, a fake clock in tests (where the recognition values are exact). First-token latency is the runtime dispatcher's own measurement.

## 3. Aggregation

- **Rates:** counters as rates over 5 min for alerting, 1 h for dashboards. Ratios are per turn (`voice_turns_started_total`) or per call (`voicesession_calls_started_total`).
- **Latency:** histogram quantiles (p50, p95, p99) over 5 min, by `tier` or `provider`. Never averaged across providers.
- **Recognition outcome mix:** `rate(voice_recognition_seconds_count[1h])` by `reason`, as a share of all recognitions.

## 4. Budgets versus measurements

| Hop | Budget p50 / p95 (ADR-0011) | Measured by | Measured value |
|---|---|---|---|
| STT final (hop 4) | 120 / 250 ms | `voice_stt_final_seconds` (from the recogniser opening, so it includes the caller's speech) | **None: no provider is active** |
| Model first token (hop 6) | 250 / 550 ms | `voice_model_first_token_seconds` | **None** |
| TTS first audio (hop 8) | 90 / 180 ms | `voice_tts_first_audio_seconds` | **None** |
| Barge-in stop | 20 ms | `voice_barge_in_cancel_seconds` | Stand-ins only, in tests; not a provider measurement |
| Recognition deadline | 30 s + 2 s grace (configured, D1/D4) | `voice_recognition_seconds` | Configuration, not a budget |

`voice_stt_final_seconds` runs from the recogniser opening, so it measures the caller's speaking time plus recognition. ADR-0011's hop 4 is the recognition after the end of speech. Comparing the two needs an end-of-speech timestamp, a refinement for when a real recogniser runs.

## 5. Alert recommendations for staging (starting thresholds; revisit after measurement)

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

- **Caller-perceived end-to-end latency** (end of speech to first audio). It needs the endpoint timestamp carried to the audio pump; this is a follow-up once a real recogniser makes it meaningful.
- **Per-call or per-caller series.** These are never measured: identity is not a label.
