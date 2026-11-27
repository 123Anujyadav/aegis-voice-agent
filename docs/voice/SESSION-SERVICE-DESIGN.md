# Session service: integration design (VA-10b)

- **Status:** DESIGN, 2026-11-27. [ADR-0041](../adr/0041-voice-session-orchestrator-hosting.md) is **Proposed** and stays so. Nothing here hosts, wires or deploys a call in `services/go/session-orchestrator`.
  - What is **built now** is host-agnostic library code in `packages/go/voicesession`, which any host needs (§9).
  - What depends on ADR-0041's acceptance is **blocked** and only specified here.
- **Sources:** `services/go/session-orchestrator/cmd/server/main.go`, `packages/go/platform` (`Service`, `Runner`, `ServiceConfig`), `packages/go/voice`, `packages/go/voicesession`.

## 1. What exists today

| Part | State |
|---|---|
| `services/go/session-orchestrator` | The Phase 2 skeleton: configuration (`CS_SESSION_ORCHESTRATOR_*` through `platform.LoadConfig`), logging, health and the lifecycle. **No runners.** Its module is on Go 1.23 and depends only on `platform` |
| `packages/go/voice`, `voicesession` | Go 1.25. The pipeline (recognition, generation, synthesis through provider ports, the recognition deadline), and the call actor (`Session`) |
| `platform.Service` | Runs registered `Runner`s (`Name`, `Run(ctx)`, `Shutdown(ctx)`). On SIGTERM, as the code behaves: runner contexts are cancelled **at once** (they are children of the signal context, `platform/server.go:137-140`) → readiness fails → drain delay → `Shutdown` in reverse registration order, bounded by `ShutdownTimeout` (25 s default). The step order in the platform's own comment (readiness before the runners' contexts) is stale. It can mount `/metrics` (`SetMetricsHandler`) |
| `voicesession.Manager` (**new, VA-10**) | One live session per call id, a bound on live sessions, the slot freed only when the session has fully ended, and an orderly shutdown |
| `Config.TextCeiling`, `Session.Effective`, `Config.Metrics` (**new**) | The service's `voice.Config` as an outer text ceiling; the configuration a call actually runs with; the session's measurements |

## 2. The proposed host (blocked by ADR-0041 O1 and O2a)

A single `Runner`, `callhost`, registered in `session-orchestrator`, after the module's Go 1.25 upgrade:

```go
// callhost — specified, NOT implemented (ADR-0041 Proposed).
type CallHost struct {
	voice    voice.Config              // validated at startup; the text ceiling and MaxSessions
	base     voice.PipelineConfig      // shared: Registry, Intel factory, Governor, Generator, Metrics, Tier, TurnTimeout
	manager  *voicesession.Manager     // NewManager(voice.MaxSessions)
	metrics  *voicesession.Metrics     // NewMetrics(voiceMetrics.Registry())
	accept   CallSource                // the call-control stream (CALL-CONTROL-CONTRACT.md §4)
}

// CallSource yields one admitted call at a time: its id and its leg.
type CallSource interface {
	Next(ctx context.Context) (voice.CallID, voicesession.CallLeg, error)
}

func (h *CallHost) Name() string { return "callhost" }

// Run admits calls until ctx ends: each becomes exactly one session.
func (h *CallHost) Run(ctx context.Context) error {
	for {
		call, leg, err := h.accept.Next(ctx)
		if err != nil {
			return ignoreCancel(err)
		}
		cfg := voicesession.Config{
			Leg: leg, Conversation: newConversation(call), Prompts: voicesession.ApprovedCatalogue(),
			Pipeline: perCall(h.base, call), TextCeiling: &h.voice, Metrics: h.metrics,
		}
		if _, err := h.manager.Start(cfg, logSummary); err != nil {
			_ = leg.Release() // duplicate, at capacity or shutting down: refused, never queued
		}
	}
}

// Shutdown drains live calls until ctx's deadline, then cancels them.
func (h *CallHost) Shutdown(ctx context.Context) error { return h.manager.Shutdown(ctx) }
```

## 3. Each question answered

| Question | Answer (and where it is enforced) |
|---|---|
| **How a call creates exactly one session** | `Manager.Start` reserves the call id under a lock before building the session. A second `Start` for a live id is refused with `ErrDuplicateCall`, so a reconnecting media stream cannot open a second actor. The slot is freed only when `Run` has returned (`TestManager_ExactlyOneSessionPerCall`). Across processes, one call reaching one process is ADR-0041 R3's session affinity (blocked) |
| **How the session builds the pipeline from `voice.Config`** | `voice.Config` is the service-level configuration: format, cadence, `MaxSessions`, `TurnTimeout`, provider configurations and the text ceiling. The host builds the shared parts of `PipelineConfig` from it once at startup, sets the per-call ids, and `voicesession.New` completes the rest (`pipelineDefaults`). No pipeline is built from configuration today, because there is no host |
| **How `ApplyTextCeiling` is applied** | Through `Config.TextCeiling = &voiceConfig`. `New` applies the session's defaults first (1,000 code points per side, from the window), then the ceiling, so the ceiling only ever **lowers** a limit (`TestEffective_TheTextCeilingOnlyLowers`). A non-positive ceiling is refused |
| **How the deadline and grace are configured** | `PipelineConfig.MaxUtteranceDuration` and `RecognitionFinalGrace`. Left at zero, the session applies the approved 30 s and 2 s, and `Session.Effective` reports them (`TestEffective_TheApprovedDefaults`). Out-of-range values (deadline outside 5–120 s, grace outside 0–10 s, negatives) are refused by `voice.NewPipeline` (`TestEffective_UnsafeSettingsAreRefused`) |
| **How the silence timer and the deadline are managed** | Two timers on one clock (the pipeline's `Clock`), never running at once. The **silence** timer is the session's: it is armed only while the floor is the caller's and nobody is talking (6 s, 2 reprompts). The **recognition deadline** is the pipeline's: it runs from the recogniser opening, with its grace. After the final transcript, the turn timeout bounds the answer. Evidence: `TestDeadlineCall_SilenceAndRecognitionAreSeparateTimers` (VA-9) |
| **How resources are released** | See §4 |
| **How shutdown handles active sessions** | See §5 |
| **How validation prevents unsafe settings** | See §6 |

## 4. Releasing a call's resources

Every path ends in `Session.finish`, which stops the pipeline, waits for its goroutines (bounded at 30 s by `endingDrainLimit`) and releases the leg. `Run` returns only after that, and only then does the `Manager` free the call's slot.

| How the call ends | Path | Released |
|---|---|---|
| **Hang-up** | The leg's `HungUp` → `finish(call_ended)` → `pipeline.Disconnect` | The open recogniser and voice streams are closed; provider child processes are stopped and joined (`process.Stop`); the model stream is aborted; the leg is released |
| **Cancellation** (shutdown, the host's context) | `Run`'s context → `finish(cancelled)` → `pipeline.Cancel` | As above |
| **Failure** | The pipeline stopping on its own → `finish(pipeline_stopped)`; a full mailbox → `finish(crashed)`; the fault budget exceeded → `finish(fault_budget)` after AP-END | As above |
| **A provider ignoring its close** | The pipeline stops reading it at the end of the recognition grace (VA-9); process children are killed after their stop timeout | Nothing of the pipeline's is held; the provider's own goroutine is its contract (`Close`) |

The caller's words live only in the session's memory (the context window) and die with it. Nothing is persisted, recorded or logged.

## 5. Service shutdown with live calls

1. SIGTERM: the `callhost` context is cancelled **at once**, so `Run` stops admitting calls; a call routed here during the drain is refused (its leg released). Readiness then fails, and the platform waits out its drain delay.
2. Live calls are untouched by that cancellation: they run on the `Manager`'s own context.
3. `Shutdown(ctx)` → `Manager.Shutdown(ctx)`:
   - no new sessions;
   - live calls continue until `ctx`'s deadline, ending on their own;
   - then each is cancelled (`finish(cancelled)`);
   - every `Run` and every summary callback is joined before it returns (`TestManager_ShutdownDrainsThenCancels`).
   - Past the deadline it still waits for the cancelled sessions to drain (bounded at 30 s by `endingDrainLimit`), which can exceed the 25 s budget; the platform then exits regardless.

**An owner decision this exposes (ties to O3):** a screening call lasts minutes, but `ShutdownTimeout` is 25 s, and a session's own drain is bounded at 30 s. A rolling deploy therefore **cancels** a call that is in progress at the deadline, with no goodbye. The options:
- (a) accept it, as with a crash (O3's trade-off);
- (b) lengthen `ShutdownTimeout` and the pod's termination grace to cover a typical call;
- (c) once wording is approved, say the goodbye before cancelling.

The recommendation is (a) for now and (b) once call-length data exists. In every case `ShutdownTimeout` should exceed the session drain bound (30 s), so a cancelled session can finish its own teardown.

## 6. Validation that prevents unsafe settings

| When | What is refused | Where |
|---|---|---|
| Service startup | Any invalid `platform.ServiceConfig`; any invalid `voice.Config` (format, cadence, `MaxSessions > 0`, `TurnTimeout > 0`, text ceilings > 0, provider configurations) | `ServiceConfig.Validate`, `voice.Config.Validate`. The host must call both and refuse to start |
| Each call | Deadline outside 5–120 s; grace outside 0–10 s; negative text limits or retries; a missing collaborator; a non-positive text ceiling; a conversation not idle; a session-owned field set by the caller | `voice.NewPipeline`, `voicesession.New` |
| Admission | A second session for a live call; more than `MaxSessions` live; a call during shutdown | `voicesession.Manager.Start` |

## 7. Configuration wiring plan (§4 of the VA-10 brief)

| Setting | Approved value | Source in the service | Applied by | Changed by VA-10? |
|---|---|---|---|---|
| Utterance deadline | 30 s | left zero; an override would be a new variable such as `CS_SESSION_ORCHESTRATOR_MAX_UTTERANCE` (**proposed**, not defined anywhere yet) | `voicesession` default → `PipelineConfig.MaxUtteranceDuration`; validated 5–120 s | No: the session already applied it (VA-9); `Effective` now states it |
| Recognition grace | 2 s | left zero | `voicesession` default (now stated) → `RecognitionFinalGrace`; validated 0–10 s | No: the same 2 s the pipeline applied |
| Silence | 6 s, 2 reprompts | left zero | `voicesession` `applyDefaults` | No |
| Text limits | 1,000 code points per side; 4,000 total; 6 exchanges | left zero | `voicesession` window and pipeline defaults (D5) | No |
| Text ceiling | `voice.Config` 4,096 / 8,192 code points | `voice.Config` | `Config.TextCeiling` → `ApplyTextCeiling` **after** the defaults | Newly applied: it can only lower a limit; with the defaults it changes nothing |
| Turn timeout | 60 s | `voice.Config.TurnTimeout` | `PipelineConfig.TurnTimeout` | No |
| Live sessions | 32 | `voice.Config.MaxSessions` | `voicesession.NewManager` | New use of an existing field |

No default or public configuration semantic is changed. `TestEffective_TheApprovedDefaults` pins every value above.

`voice.Config` has no environment loader yet; the host maps `CS_SESSION_ORCHESTRATOR_*` onto it. That mapping is service code, so it waits with the host.

## 8. Dependency map

```
services/go/session-orchestrator  (Go 1.23 → 1.25: blocked, O2a)
 └─ callhost Runner  (blocked, O1/O2a)
     ├─ platform        Service, Runner, health, /metrics
     ├─ CallSource      call-control stream from media-relay  (blocked: O2b contract, R3 affinity, R4 relay)
     ├─ voicesession    Manager, Session, Config, Metrics       (built)
     │   ├─ conversation   engine, per call (voiceintel.Bridge)  (built, frozen)
     │   └─ voice          Pipeline, Config, VoiceMetrics        (built)
     │       ├─ speech     STT/TTS ports                         (frozen)
     │       ├─ runtime    model dispatcher                      (frozen)
     │       ├─ audiointel VAD, endpoint, barge-in               (built)
     │       └─ providers  whispercpp, whispercli, piper, …      (built; activation blocked: OD-17, OD-5)
     └─ external: carrier/CPaaS, mTLS/workload identity, real providers, paid inference  (blocked)
```

## 9. Work completed now versus blocked

| Item | State | Blocked by |
|---|---|---|
| One session per call, live-session bound, release, orderly shutdown (`Manager`) | **Built and tested** | — |
| `voice.Config` as the text ceiling, applied after the defaults (`TextCeiling`) | **Built and tested** | — |
| The configuration a call runs with (`Effective`), and the approved defaults pinned | **Built and tested** | — |
| The session's and the pipeline's metrics (`OBSERVABILITY.md`) | **Built and tested** | — |
| The `callhost` runner, the Go 1.25 upgrade of the service | Specified (§2) | ADR-0041 O1, O2a |
| The call-control contract in `contracts/proto` and `CallSource` | Draft exists | O2b |
| Session affinity from `media-relay`; the internal media relay | Specified in ADR-0041 | R3, R4, O1 |
| Environment mapping onto `voice.Config` | Specified (§7) | The host |
| `/metrics` exposure and alerting in staging | Specified (`OBSERVABILITY.md`) | The host; P1-38 staging |
| Real recognisers, voices and models | — | OD-17, OD-5, the LLM category |
