# VA-5: Voice Session Orchestrator — technical design

- **Status:** design only, for owner review, 2026-11-21. **No production orchestrator code exists or is authorised.** Owner authorisation of 2026-11-21: "VA-5 — Design only".
- **Branch:** `feat/p3-va-callflow-harness`, worktree `p3-voice-plan`, based on `main` `0122752`.
- **Builds on:**
  - G1 `490fe9e`: the recogniser's confidence reaches the engine.
  - G7 `423bbca`: a turn its deadline reclaimed is reported as a timeout.
  - G10 `4cef2b3`: every turn produces one `TurnReport`.
  - The VA-1 to VA-4 scenario tests and the test call driver (`packages/go/voice/callflow_*_test.go`).
- **Companion documents:**
  - [`SESSION-ORCHESTRATOR-RESPONSIBILITIES.md`](SESSION-ORCHESTRATOR-RESPONSIBILITIES.md): R1–R9 and the gaps table.
  - [`FREEZE-EXCEPTION-ANALYSIS-G3-G6-G8.md`](FREEZE-EXCEPTION-ANALYSIS-G3-G6-G8.md): the frozen-engine gaps, each with a verified alternative.
  - [`G4-G5-CALLER-WORDING-PROPOSAL.md`](G4-G5-CALLER-WORDING-PROPOSAL.md): proposed caller-facing wording, awaiting approval.
- **Conventions:**
  - "Engine" is the frozen conversation engine (`packages/go/conversation`).
  - "Pipeline" is `voice.Pipeline` (`packages/go/voice`, not frozen).
  - "Orchestrator" is the new component designed here.
  - "Announcement" is the legally required opening statement (I1). The repository's ubiquitous language says it "is not a greeting". The engine's state for that turn is named `greeting`.

## 1. What the orchestrator is for

The pipeline runs a caller's turn: recognition, the engine's plan, generation, synthesis and playback. It sends the engine exactly one kind of event, the caller's utterance. The engine needs the whole call lifecycle (R1–R9), and today nothing sends it (G2).

**The orchestrator is that missing component.** It owns the call from answer to cleanup. It is the only writer of engine events. It decides what the agent says when the caller did not ask, using approved wording only. It holds the bounded, in-memory context that continuity needs.

It is deliberately thin. It makes no acoustic judgement (audio intelligence does), no dialogue decision (the engine does), and no authorisation decision (governance does). It never speaks wording that has not been approved.

## 2. Architecture

```mermaid
flowchart LR
  subgraph Telephony["Telephony (call leg) — not designed here"]
    CL[CallLeg port<br/>answer / frames in / frames out / hang-up]
  end

  subgraph Orchestrator["voicesession (NEW, not frozen)"]
    O[Session actor<br/>one goroutine, one mailbox]
    DW[DialogueWindow<br/>bounded, in memory]
    PL[PromptLibrary<br/>approved wording only]
    SP[SilencePolicy<br/>timers, reprompt budget]
  end

  subgraph Voice["voice (not frozen)"]
    P[Pipeline<br/>turns, barge-in, floor]
    AI[audio intelligence<br/>VAD / endpoint / barge-in]
  end

  subgraph Speech["speech (FROZEN)"]
    REG[Registry / router]
    STT[Recogniser]
    TTS[Voice]
  end

  subgraph Conv["conversation (FROZEN)"]
    E[Conversation engine<br/>FSM, policy, planner, context]
  end

  RT[runtime.Dispatcher<br/>model generation]
  GOV[governance]

  CL -- "inbound frames" --> P
  P -- "outbound frames" --> CL
  CL -- "answered / hung up" --> O
  P -- "Planner.Handle(utterance)" --> O
  O -- "every engine event, serialised" --> E
  P -- "TurnReport, state events" --> O
  O -- "Speak(prompt) / Cancel / Disconnect" --> P
  P --> AI
  P --> REG --> STT & TTS
  P --> RT
  P --> GOV
  O --- DW & PL & SP
```

**Package placement:**
- **A new library package, `packages/go/voicesession`,** that imports `voice`, `conversation` (through `voiceintel.Bridge`) and `speech`.
- It cannot live in `voice`: it builds its engine through `voiceintel.Bridge`, and `voiceintel` imports `voice`, so placing it in `voice` would be an import cycle.
- Nothing in the frozen modules imports it.
- **The process that hosts it is a separate decision.**
  - The obvious candidate is the existing, empty `services/go/session-orchestrator` scaffold ("No runners exist at Phase 2").
  - `ARCHITECTURE_FREEZE.md` lists it as a critical module (≥ 90% coverage) in the telephony plane.
  - So hosting it there is an architecture decision for you, not a default.

## 3. Ownership: who owns what, and which events it delivers

| Responsibility | Owner | Trigger it reacts to | Engine event it delivers | Pipeline call it makes |
|---|---|---|---|---|
| R1 call start | Orchestrator | `CallLeg` answered | `EventStart` | `Start(ctx)` |
| Announcement (G5, I1) | Orchestrator plans; pipeline speaks | Engine plan `respond (greeting)` | — | `Speak(Announcement, non-interruptible)` |
| R2 announcement finished | Orchestrator | `SpeakReport completed` for the announcement | `EventGreetingComplete` (engine → `listening`) | — |
| Opening question (G5) | Orchestrator prompt, spoken while the engine already listens | R2 done | — (an orchestrator prompt: no engine event, even if interrupted) | `Speak(opening question)` after approval |
| Recognition and confidence | Pipeline (G1) | VAD onset / endpoint | — | — |
| Caller utterance | Pipeline, through the orchestrator | Final transcript | `EventUtterance` (via `Planner.Handle`) | — |
| R3 agent turn finished | Orchestrator | `TurnReport` with `Planned` and outcome `completed`, `timeout` or `denied` (never `interrupted`, `failed` or `cancelled`), and the plan not terminal | `EventSpeechComplete` | — |
| Clarification spoken (G4) | Orchestrator plans; pipeline speaks | Plan `clarify` / `confirm` / `ask` | — | `Speak(clarification prompt)` after approval |
| R4 barge-in | Orchestrator | State event `speaking -> interrupted`, **only while the speech is an engine-planned turn** (an answer or a planned clarification). An orchestrator prompt (opening, reprompt, apology) interrupted while the engine awaits sends nothing: the engine keeps its state and expectation, and the interruption is not counted toward the engine's `interruption_storm` limit (6) | `EventInterrupt` (`InterruptionUser`) | — |
| R5 silence (G6) | Orchestrator (`SilencePolicy`) | Silence timer | **Not sent** (alternative B) | `Speak(reprompt)` after approval |
| R6 call-level timeout (G3) | Orchestrator | Inactivity budget spent, engine awaiting | `EventTimeout` (only from an awaiting state) | `Speak(goodbye)` then `Disconnect` |
| Turn timeout (G7) | Pipeline reports; orchestrator closes | `TurnReport` `timeout` | `EventSpeechComplete` (closes the turn) | optional `Speak(apology)` after approval |
| R7 provider fault (G8, G10) | Orchestrator | `TurnReport` `failed` with `Planned` (a recogniser fault before planning sends nothing) | `EventFault`, then `Recover()` | optional `Speak(apology)` after approval |
| Context snapshot | Orchestrator | After each R3, in whatever awaiting state the engine entered. `Recover()` always returns to `listening`, so an expectation set by the failed turn's predecessor is dropped on recovery | (`Context().TakeSnapshot`) | — |
| Dialogue window | Orchestrator | Utterance and answered turn | — | supplies `Messages` for generation |
| Transfer / escalate / end plans | Orchestrator, then telephony | Plan `transfer` / `escalate` / `end`. The engine is **already terminal** when `Handle` returns (each such plan carries a terminal `NextState`); no R3 follows | — | `Speak(hand-off / goodbye)` after approval, then the `CallLeg` action and `Ending` |
| R8 hang-up / disconnect | Orchestrator | `CallLeg` hung up | `EventHangup` | `Disconnect()` |
| R9 cancellation | Orchestrator | Supervisor / shutdown | `EventHangup` (reason `cancelled`) | `Cancel(reason)` |
| Cleanup | Orchestrator | Pipeline `Done()` | — | discard window and snapshots |
| Floor, barge-in, stale-audio guard | Pipeline (unchanged) | Audio intelligence | — | — |
| Authorisation to speak | Governance (unchanged) | Every `Speak` and every answer | — | — |

## 4. Interfaces (sketches; signatures for review, not code)

### 4.1 New in the orchestrator package

```go
package voicesession

// CallLeg is the telephony side of one call. Implemented by the telephony
// adapter (not designed here); faked in tests.
type CallLeg interface {
    CallID() string
    Answered() <-chan struct{}            // the carrier connected the caller
    HungUp() <-chan HangupCause           // the caller or carrier ended the leg
    Frames() <-chan media.Frame           // inbound caller audio
    Output() voice.FrameSink              // outbound agent audio
    Transfer(ctx context.Context, target string) error  // owner-approved targets only
    Release(ctx context.Context) error    // hang up our side
}

// PromptLibrary returns APPROVED wording only. A prompt that has not been
// approved does not exist, and the orchestrator says nothing in its place.
type PromptLibrary interface {
    Prompt(kind PromptKind, lang speech.Language, v PromptVars) (Prompt, bool)
}

type PromptKind string // announcement, opening, silence_1, clarify_noise, … (wording proposal IDs)

type Prompt struct {
    ID          string // stable id, the only thing logged
    Text        string // the words; never logged
    Interruptible bool // false for the announcement (INV-CV-2, I1)
}

// Session is one call. Created per call, never reused.
type Session struct { /* actor state; see §6 */ }

func New(cfg Config) (*Session, error)
func (s *Session) Run(ctx context.Context) error // blocks until the call is over
```

### 4.2 Needed from the pipeline (voice package; each a separate, owner-approved change)

| Addition | Why | Gap |
|---|---|---|
| `Pipeline.Speak(ctx, SpeakRequest) error`: an agent-initiated turn that synthesises fixed catalogue text, or plays a pre-rendered clip. No model call. Governed as `speak` like any answer. **Non-blocking:** it returns once the speech has started (or been refused); completion arrives as a `SpeakReport` (completed / interrupted / failed / timeout, frames spoken, prompt ID and version) through the observer, so the actor keeps serving hang-ups and `Handle` requests while it plays | Lets the agent speak first and say approved prompts | G5, G4 |
| `SpeakRequest.Interruptible`: false makes `interruptController.take` refuse while that speech plays | The announcement is non-yielding (INV-CV-2, I1) | G5 |
| `SpeakRequest.Clip`: optional pre-rendered audio for the announcement version and locale | A fixed legal statement should not depend on a live synthesiser (wording proposal §2.4) | G5 |
| `PipelineConfig.History`: a port the pipeline asks for the prior turns to send to the model | The model today receives only the current utterance (`pipeline.go`, `GenerateSpec.Messages`) | Continuity (§9) |
| `TurnReportObserver` | **Done** (G10, `4cef2b3`) | G10 |
| `OutcomeTimeout` reported | **Done** (G7, `423bbca`) | G7 |

## 5. Lifecycle states (the orchestrator's own, not the engine's)

```mermaid
stateDiagram-v2
  [*] --> Created
  Created --> Answering: Run
  Answering --> Announcing: CallLeg answered / EventStart, Pipeline.Start
  Answering --> Ended: hung up before answer
  Announcing --> Conversing: announcement and opening spoken / EventGreetingComplete
  Announcing --> Ending: hung up, or announcement failed (no lawful basis to continue)
  Conversing --> Conversing: turn reports, barge-ins, reprompts
  Conversing --> Recovering: TurnReport failed / EventFault
  Recovering --> Conversing: Recover() -> listening
  Recovering --> Ending: no snapshot (engine escalated), recovery failed, or hang-up
  Conversing --> Ending: hang-up, call-level timeout, end/transfer/escalate plan, cancellation
  Ending --> Ended: Pipeline Done, CallLeg released, window discarded
  Ended --> [*]
```

**Invariants:**
- Exactly one engine `Conversation` and one `Pipeline` per session, created together and discarded together.
- `Ending` is entered once, through one function. It records the end reason, delivers the engine's terminal event (if the engine is not already terminal), stops the pipeline, releases the leg, and discards the in-memory context.
- **If the announcement cannot be played** (voice unavailable and no pre-rendered clip), the call is not screened. The announcement is the caller's lawful basis (I1, ADR-0012), so the session ends through `Ending` with a recorded reason. What then happens to the call is a product and telephony decision (wording proposal §2.4).

## 6. Thread safety and event serialisation

**The engine's `Handle` takes no lock** (G2 finding). The orchestrator is an actor:
- **One goroutine owns the `Conversation`**, the dialogue window, the snapshots and the silence timers. Nothing else touches them.
- **Every input arrives in one bounded mailbox, a single Go channel.** Not one channel per input kind: a `select` across several channels does not preserve arrival order, and the ordering below depends on it. The mailbox carries:
  - pipeline utterances, as a request carrying a reply channel;
  - turn reports;
  - state events;
  - call-leg signals;
  - timers.
- **`Planner.Handle` (pipeline turn goroutine) is a blocking request/reply** into the mailbox. `Handle` takes no context, so it is bounded by the orchestrator's own plan timeout (configurable, proposed 2 s). On expiry `Handle` returns an error, and the pipeline fails the turn (`invalid_output`, stage plan). The actor replies with the plan.
- **The turn-closure gate (closing events before the next utterance).**
  - The pipeline returns to `listening` (`yieldFloor`) before it delivers the turn's report. A fast caller's next utterance can therefore reach the mailbox before the R3 or R7 that closes the previous turn, while the engine is still in `speaking`. The engine would treat those words as an overlap and drop them.
  - So the actor records an **open planned turn** from the moment it returns a plan that puts the engine in `speaking`, and an open announcement from `EventStart`.
  - A `Handle` request that arrives while a turn is open is held in an internal FIFO, not delivered.
  - It is released once that turn is closed:
    - by R2 (the announcement);
    - by R3 (completed / timeout / denied);
    - by R7 + `Recover()` (failed);
    - by R4 (barge-in);
    - or by the actor's own closure timeout, which closes it with R3 and records it.
  - The held request still counts against the plan timeout above.
- **The R4 hook runs on the pipeline's ingest goroutine while the floor lock is held** (`bargein.go`, `take`). It only enqueues, with a non-blocking send.
  - If the mailbox is full, the session faults safely (`Ending`, reason `crashed`) rather than block the audio path.
  - The hook never calls back into the pipeline.
- **Ordering.** The barge-in event is enqueued on the ingest goroutine before that goroutine can open the caller's next turn (`beginTurn` runs later on the same goroutine). The next utterance's `Handle` request is enqueued later still, from the recognition goroutine. Because the mailbox is FIFO, the engine sees the interrupt before the barge-in speech. This is the ordering VA-1's flake proved necessary (G9).
- **Turn reports are not ordered across turns (G9).** The actor never infers a barge-in from an `interrupted` report, and a late `interrupted` report closes nothing (the turn was already closed by R4). It uses reports only for R3, R7 and accounting.
- **Speech origin.** The actor tags every piece of agent speech as engine-planned (an answer, or a planned clarification prompt) or orchestrator-initiated (announcement, opening, reprompt, apology, goodbye). R4 is sent only for the first kind (§3).
- **No observer callback blocks.** Pipeline callbacks enqueue and return; the test observers already work this way.
- **Snapshots and `Recover()`** run on the actor goroutine, so they are serialised with every event by construction.

## 7. Sequence diagrams

### 7.1 Call start, announcement and opening question (G5; I1; INV-CV-2)

```mermaid
sequenceDiagram
  participant T as CallLeg
  participant O as Orchestrator (actor)
  participant E as Engine
  participant P as Pipeline
  T->>O: Answered
  O->>E: EventStart
  E-->>O: plan respond (greeting), state greeting
  O->>P: Start(ctx)
  O->>P: Speak(Announcement vN, locale, Interruptible=false)
  Note over P: barge-in refused while the announcement plays.<br/>Caller speech is NOT recognised (turns open only in listening)
  P-->>O: SpeakReport completed (announcement id, version)
  O-->>T: announcement_played(version), evidence (domain 14)
  O->>E: EventGreetingComplete
  E-->>O: wait (awaiting_caller), state listening
  O->>O: TakeSnapshot("opening")
  O->>P: Speak(opening question, Interruptible=true), approved wording only
  Note over O,E: an interrupted opening question sends no engine event.<br/>The engine already listens, and the caller's words become the first turn
```
- **Caller speech during the announcement is lost.** The pipeline opens a turn only in `listening`, so nothing the caller says while the announcement plays is recognised. That is acceptable because the opening question follows. Queueing it, as the engine's `floor_queued` intends, would need a pipeline change and is not proposed.
- If the caller hangs up during the announcement, nothing durable is created (ADR-0012 §5.1). The call summary for that case carries no number and no audio.

### 7.2 A normal turn

```mermaid
sequenceDiagram
  participant P as Pipeline
  participant O as Orchestrator
  participant E as Engine
  participant M as Model (runtime)
  P->>P: onset, recognition, final transcript (with confidence, G1)
  P->>O: Planner.Handle(EventUtterance)
  O->>E: EventUtterance
  E-->>O: plan respond
  O-->>P: plan
  P->>O: History() (bounded window, §9)
  P->>M: Generate(System, window + utterance)
  M-->>P: tokens → chunks → voice → frames → CallLeg
  P-->>O: TurnReport completed, Planned, frames>0
  O->>E: EventSpeechComplete
  E-->>O: wait, state listening (or a constrained state)
  O->>O: append the exchange to the window, TakeSnapshot("turn_n")
```

### 7.3 Barge-in

```mermaid
sequenceDiagram
  participant A as Audio intelligence (ingest goroutine)
  participant P as Pipeline
  participant O as Orchestrator
  participant E as Engine
  A->>P: barge-in detected (agent holds the floor)
  P->>P: take(): generation+1, abort turn, speaking→interrupted→listening
  P-->>O: state event speaking→interrupted (enqueue only)
  O->>E: EventInterrupt(InterruptionUser)
  E-->>O: ignore (interrupted_user), state listening
  P->>O: Planner.Handle(barge-in speech), later, same FIFO
  O->>E: EventUtterance
  E-->>O: plan respond
  P-->>O: TurnReport interrupted (old turn, may arrive late, G9), no event
```

### 7.4 Silence and reprompt (G6 alternative B; wording per G4, pending)

```mermaid
sequenceDiagram
  participant O as Orchestrator (SilencePolicy)
  participant P as Pipeline
  participant E as Engine
  Note over E: engine stays in its awaiting state, EventSilence is never sent
  O->>O: silence timer (no onset for N s)
  alt reprompt budget left and wording approved
    O->>P: Speak(reprompt)
    P-->>O: SpeakReport
  else budget spent
    O->>P: Speak(goodbye) if approved
    O->>E: EventTimeout (from an awaiting state: declared)
    E-->>O: end, state timeout
    O->>O: Ending(reason timeout)
  end
  Note over O,E: a caller who speaks at any point is heard: the engine never left its awaiting state
```

### 7.5 Provider fault and recovery (G8 alternative; G10)

```mermaid
sequenceDiagram
  participant P as Pipeline
  participant O as Orchestrator
  participant E as Engine
  P-->>O: TurnReport failed (stage synthesise / generate / recognise / audio_out)
  alt Planned (the engine is speaking)
    O->>E: EventFault(stage)
    E-->>O: wait (fault), state error
    O->>E: Recover()
    E-->>O: state listening (context restored to the last turn boundary)
    O->>P: Speak(apology), only if approved (G4)
  else not planned (recogniser fault)
    Note over O,E: engine still listening, nothing to close
  end
  Note over O: repeated faults: escalate per policy (owner decision)
```

### 7.6 Turn timeout (G7; G3 alternative)

```mermaid
sequenceDiagram
  participant P as Pipeline
  participant O as Orchestrator
  participant E as Engine
  P-->>O: TurnReport timeout (turn_timeout), Planned
  O->>E: EventSpeechComplete (close the agent's turn, NOT EventTimeout)
  E-->>O: wait, state listening
  O->>P: Speak(apology), only if approved (G4)
```

### 7.7 Hang-up, cancellation and cleanup

```mermaid
sequenceDiagram
  participant T as CallLeg
  participant O as Orchestrator
  participant E as Engine
  participant P as Pipeline
  T-->>O: HungUp(cause)
  O->>E: EventHangup
  O->>P: Disconnect()
  P-->>O: TurnReport cancelled (call_ended) for any turn in flight
  P-->>O: Done
  O->>T: Release (idempotent)
  O->>O: discard window, snapshots, timers, then emit the call summary (codes and counts only)
```
Cancellation (R9) is the same path, with `Pipeline.Cancel(reason)` and `EventHangup` carrying reason `cancelled`.

## 8. Failure handling

| Signal | Orchestrator action | Engine | Caller hears (pending G4) |
|---|---|---|---|
| `TurnReport completed (ok)` | R3, append to the window, snapshot | `speech_complete` | the answer |
| `completed (no_response)` + clarify / confirm / ask | Speak the clarification prompt that matches the plan's expectation, then R3. Only a `clarify` plan with no expectation can use the label-free prompt (wording proposal §3.3); the rest wait for approved labels | `speech_complete` after the prompt, into the state the plan's expectation names | clarification wording |
| `completed (no_response)` + transfer / escalate / end | Speak the hand-off or goodbye if approved, then the leg action and `Ending`. **No R3:** the engine became terminal when it planned | already terminal | hand-off / goodbye wording |
| `completed (empty_transcript)` | Nothing; count it toward the silence policy | — | — |
| `failed`, stage recognise | Count it; after N consecutive, escalate or end per policy | — (engine still listening) | nothing: the caller is heard on the next attempt (wording proposal §3.4) |
| `failed`, any later stage | `EventFault` → `Recover()`; apology if approved | error → listening | apology wording |
| `timeout` | R3 (close the turn); apology if approved | listening | apology wording |
| `denied` | R3 if `Planned`; no other event is defined (R9) | listening | owner decision |
| `interrupted` | none (R4 came from the state event) | — | — |
| `cancelled` | none (the session is ending) | — | — |
| `Recover()` escalates (no snapshot) | `Ending(escalated)` → hand-off | escalated | hand-off wording |
| Mailbox full, or invariant violated | `Ending(crashed)`; release the leg | `EventHangup` | nothing (cannot speak safely) |
| `Speak(Announcement)` fails | `Ending(no_lawful_basis)` | `EventHangup` | nothing (owner decision on the call) |
| `Handle` returns an error (a refused transition, `ErrTerminal`) | Never act on the returned plan. Reply to the pipeline with the error (the turn fails at stage plan). If the engine is terminal, go to `Ending` | unchanged | nothing |

**Repeated-fault policy:**
- A per-call budget (for example two faults) after which the call is escalated or ended rather than retried.
- The numbers are owner decisions, not invented here.

## 9. Context continuity

**What exists, measured:**
- **The engine keeps exactly one conversation context entry, `last_intent`,** rewritten on every utterance (`engine.go`, `handleUtterance`).
  - Its context engine supports more: five scopes, a 10-minute default TTL, at most 256 entries per scope, and 8 snapshots.
  - Nothing else writes to it.
- **The language model receives only the current utterance:** `GenerateSpec.Messages` is the single user message (`pipeline.go`). The model has no memory of earlier turns, so "and what about the other one?" cannot be answered.
- **VA-4 does not prove continuity,** as its test name now says (`TestCallFlow_OneConversationAnswersManyTurns`). It proves one conversation spans many turns without restarting.

**Design: a bounded, per-call dialogue window, in memory only.**
- **What it holds:**
  - the last N exchanges, as (caller utterance, agent answer) text, for that call only;
  - bounded by count (for example 6 exchanges) and by characters (for example 4,000), with the oldest dropped first;
  - always well under the model's `MaxContextTokens`, where the runtime trims further.
- **Lifetime:** the call. Discarded in `Ending`. Never written to disk, a database, a log, a metric label or an event. Transcript text is SENSITIVE (engine `Utterance.Text`) and personal (`governance.ClassPersonal`).
- **What enters it:**
  - only the final transcript of a turn the engine planned and answered, and the text actually submitted for synthesis;
  - a turn the caller interrupted adds only the part spoken before the interruption, or nothing (a design choice for review);
  - unrecognised, denied and cancelled turns add nothing.
- **Structured facts:**
  - Slot values the engine resolves (for example an account type) go into the engine's own context (`ScopeConversation`), with their sensitivity, through `Context().Set`.
  - They are then snapshotted and restored on recovery by the engine's existing rules.
  - The free-text window is not snapshotted: on recovery it keeps only exchanges completed before the snapshot.
- **What it never does:**
  - carry anything across calls (`ScopeSession` and `ScopeShared` stay unused until the owner decides on retention);
  - summarise with a model (that is paid inference, not authorised);
  - store transcripts (conversation storage and retention are out of scope by owner instruction).
- **Safety bounds:**
  - fixed caps, enforced on write;
  - no unbounded growth on a long call;
  - one window per call, owned by the actor goroutine;
  - a test that a 1,000-turn call keeps the window at its cap.

**Open decisions:** N, the character cap, interrupted-turn handling, and whether any cross-call memory is ever wanted. The last would need a retention decision and is not proposed here.

### 9.1 Recommended limits (2026-11-21, used as VA-5b's configurable defaults)

| Limit | Recommendation | Why |
|---|---|---|
| Retained exchanges | **6** (one exchange = one caller utterance and the agent's answer to it) | A screening call is short, typically a handful of turns. Six covers "who, why, a follow-up, a correction" with room to spare, and keeps the prompt small for the latency budget (ADR-0011: p50 ≤ 900 ms) |
| Total size | **4,000 characters** across the window (about 1,000 tokens) | Far below any model's context ceiling (the local test model declares 8,192 tokens), so the runtime never has to trim mid-exchange. Generation cost and latency grow with the prompt |
| Per side of an exchange | **1,000 characters**, truncated at the end with no marker | One long answer cannot evict the whole history |
| At the limit | **Drop the oldest whole exchange** until both caps hold. Never drop half an exchange | A half exchange (a question without its answer) misleads the model more than a missing one |
| Summarising | **No: discard** | Summarising needs a model call, which is paid inference and not authorised. A summary is also a new derived record of the caller's words, which is a retention question (ADR-0012) |
| Interrupted turns | **Not added** | The answer was cut off and the caller's next words follow. Adding a half-heard answer would make the model believe the caller heard it |
| Unplanned, denied, failed, timed-out and cancelled turns | **Not added** | Only an answered exchange is context |
| Lifetime | **The call.** In memory, owned by the session actor, discarded at `Ending` | Never persisted, logged, published or put in an event |

All of these are `voicesession` configuration with these values as defaults, so changing them is a one-line decision.

## 10. Integration boundaries

**What exists today** (repository survey of 2026-11-21). The frozen list is the Phase 14 thirteen (`docs/phase14/DEPENDENCY_MAP.md`). `voice` is not frozen, as `docs/phase14/DEPENDENCY_MAP.md` and the 2026-11-10 resolution in `docs/phase19/INTEGRATION-DEPENDENCY-MATRIX.md` record; the older Phase 13 map and `voiceintel/go.mod` still say otherwise:

| Package or service | Frozen | What it is | Relevance |
|---|---|---|---|
| `packages/go/telephony` | **Yes** | The call state machine (`TelephonyRuntime`, `CallCoordinator`, `CallSession`). Its `Provider` port (Dial / Answer / Reject / Hangup) has no implementation. "No SIP, no RTP, no WebRTC, no audio" | The `CallLeg` adapter sits on top of it. It is not changed |
| `packages/go/media` | **Yes** | Frame transport between the carrier adapter and STT/TTS | Frames in and out of the pipeline. Not changed |
| `packages/go/speech`, `conversation`, `governance`, `runtime`, `audiointel`, `audiobridge` | **Yes** | Providers and routing; engine; authorisation; generation; VAD and barge-in; speech-controller adapter | Used as they are |
| `packages/go/voice` | No | The pipeline | `Speak`, non-interruptible speech and the `History` port are added here (owner-approved changes only) |
| `packages/go/voiceintel` | No | `Bridge`: builds the engine with the intent classifier and exposes `Planner`, `Conversation`, `Engine` | The orchestrator gets its `Conversation` from here, so the engine is configured in one place |
| `services/go/voice` | No | Builds `voiceintel.Bridge`. "It does NOT construct a voice.Pipeline" | Nothing constructs a pipeline in production today |
| `services/go/session-orchestrator` | Scaffold (telephony plane, critical module) | Empty: "No runners exist at Phase 2" | Candidate host for the orchestrator (owner decision, §2) |
| `services/go/telephony-gateway`, `media-relay`, `speech-streaming` | Scaffolds | Lifecycle only: "no carrier adapter, no call path" | Not designed here |
| Android `PreFilterScreeningService` | — | On-device `CallScreeningService` (ADR-0002 Stage 1) | Decides whether a call is screened. No audio |

**Contracts at each boundary:**

| Boundary | Today | Orchestrator's contract |
|---|---|---|
| Telephony → orchestrator | Nothing: no carrier adapter, no call path | `CallLeg` port (§4.1), implemented over `telephony.Provider` and `media` by a future adapter. Telephony owns signalling, media transport and transfer targets |
| Orchestrator → pipeline | Test driver only | `Start`, `Speak` (new), `Cancel`, `Disconnect`, `TurnReportObserver`, state events |
| Pipeline → speech | Registry / router (frozen) | Unchanged |
| Pipeline / orchestrator → engine | The pipeline sends utterances only | The orchestrator sends every event, serialised, to the `Conversation` from `voiceintel.Bridge` |
| Pipeline → runtime | Single-message generation | Window supplied through `History` (new) |
| Everything → governance | Every answer governed as `speak` | Every `Speak` governed the same way |
| Orchestrator → storage | None exists (`transcript-service` is a scaffold) | **None.** No transcript, audio or context leaves the process. Retention (ADR-0012) is out of scope until owner approval |
| Orchestrator → events | — | Codes, versions and counts only (I7: payloads carry identifiers, not personal content) |

**Hang-up ordering, which the telephony adapter must honour.** On hang-up the orchestrator calls `Disconnect` before the media leg is released. Otherwise the pipeline sees a delivery failure first and reports the turn as `failed` at `audio_out` rather than cut short (`SESSION-ORCHESTRATOR-RESPONSIBILITIES.md`, G10 limitation).

## 11. How each gap is addressed

| Gap | Resolution in this design | Code change needed | Approval needed |
|---|---|---|---|
| G2 no lifecycle events | The orchestrator sends R1–R9 (§3, §7) | New package | VA-5 implementation |
| G3 timeout refused while speaking | Turn timeout closes the turn (R3); `EventTimeout` only from awaiting states | None in the engine | Confirm the alternative |
| G4 no caller-facing fallback | Prompts only from an approved `PromptLibrary`; none invented | Library + `Speak` | **Wording approval** |
| G5 cannot speak first | `Pipeline.Speak`; a non-interruptible Announcement, then the opening question | Voice package | VA-5 implementation + wording + legal review |
| G6 silence deafens the engine | `EventSilence` never sent; the orchestrator owns silence | None in the engine | Confirm the alternative |
| G7 timeout not reported | Done (`423bbca`) | — | — |
| G8 error unrecoverable | Snapshot per turn; `EventFault` then `Recover()` | None in the engine | Confirm the alternative |
| G9 outcomes unordered | R4 from the state event; FIFO mailbox | None | — |
| G10 outcomes ambiguous | Done (`4cef2b3`); R3 from `TurnReport.Planned` | — | — |

## 12. Test strategy

1. **Unit, deterministic:** the actor with a fake `CallLeg`, the real engine, the real pipeline on the existing stand-ins (as VA-1 to VA-4 do), and an injected clock for silence and inactivity timers.
2. **Scenario parity:** every VA-1 to VA-4 scenario re-run through the orchestrator instead of the test driver.
   - The engine traces are the same except where this design deliberately changes the mapping, and those differences are asserted:
     - a timed-out turn is closed with R3, where the driver sends R6;
     - a failed planned turn gets R7 + `Recover()`, where the driver sends R7 alone and VA-3 closed it with R3;
     - an unplanned failure gets nothing (already true of the driver);
     - an interrupted orchestrator prompt gets no R4.
   - The driver's `AfterReport` is updated to the design's mapping in VA-5b.
3. **New scenarios:**
   - announcement non-interruptible, and evidenced by version;
   - reprompt budget then call-level timeout;
   - fault → recover with a snapshot;
   - fault with no snapshot → escalation;
   - repeated-fault budget;
   - hang-up at every stage (one report, `cancelled`);
   - transfer / escalate / end plans;
   - a 1,000-turn call keeps the dialogue window at its cap;
   - the mailbox full → safe fault.
4. **Concurrency:** `-race` in the Linux container, repeated (`-count` ≥ 25). A stress test with barge-ins every turn and random hang-ups. Goroutine-leak checks (`assertNoGoroutineLeak`).
5. **Privacy:** a test that no transcript or answer text reaches logs, metric labels, events or the call summary. Codes, counts and lengths only.
6. **Not covered until approved:** real audio, real providers, latency budgets, telephony, wording.

## 13. Owner decisions and external dependencies

| # | Decision or dependency | Blocks |
|---|---|---|
| 1 | Confirm the G3, G6 and G8 alternatives, or approve a freeze exception | VA-5 implementation detail |
| 2 | Approve G4/G5 wording (separate proposal) | Any new caller-facing speech |
| 3 | Silence timings and reprompt budget; call-level inactivity budget; repeated-fault budget. The engine's own `IdleTimeout` (20 s, read through `Conversation.Idle()`, which nothing fires) must be configured no shorter than the orchestrator's silence budget, or the two must be the same number | `SilencePolicy` defaults |
| 4 | Dialogue window caps; interrupted-turn handling | Continuity |
| 5 | What happens to a call whose announcement cannot be played; a pre-rendered announcement clip | Announcement failure path |
| 6 | Telephony adapter and transfer targets. X4 (DID pool, CPaaS contract, forwarding matrix) is not approved; the telephony staging gate P1-38 is NO-GO | Any real call |
| 7 | Speech models (OD-17, deferred 2026-11-04) and voice selection (OD-5, depends on OD-17) | Real recognition and synthesis |
| 8 | Paid inference (the LLM category) | A real model behind generation |
| 9 | Consent UI with identity's consent records (OD-4) | Real callers (ADR-0012 consent rules) |
| 10 | Legal review of the announcement wording, including the recording statement; the naming review (F26) | Publishing an Announcement version |
| 11 | Host process for the orchestrator (`services/go/session-orchestrator` or other) | Deployment, never before the items above |
| 12 | OD-12 independent human security review (deferred; mandatory before Play or production) | Release |

## 14. Proposed implementation milestones (superseded: see §15)

1. **VA-5a:** `Pipeline.Speak` and non-interruptible speech (voice package), test-first. No wording: tests use placeholder text marked test-only.
2. **VA-5b:** the `voicesession` actor with a fake `CallLeg`: R1–R9, snapshots and recovery, and VA-1 to VA-4 parity.
3. **VA-5c:** `SilencePolicy` and `PromptLibrary`, wired to approved wording only.
4. **VA-5d:** the dialogue window and the `History` port, with privacy tests.
5. **VA-5e:** concurrency, leak and privacy hardening; an independent AI review; the owner's human review where security-relevant.

## 15. As implemented (VA-5a and VA-5b, 2026-11-21)

The owner authorised VA-5a and VA-5b together, with the context window and the G3, G6 and G8 alternatives. VA-5c to VA-5e were folded in, except approved wording, which still does not exist.

**Commits (local):**

| Commit | What |
|---|---|
| `0ab5b7b`, `7e310f6` | VA-5a: `Pipeline.Speak`, non-interruptible speech, `SpeakReport`; review fixes |
| `cd0be2d` | The `History` port; the window limits in §9.1 |
| `451dc2f` | VA-5b: `packages/go/voicesession` |
| (the next commit) | VA-5b review fixes, `SpeakTurn`, this section |

**What matches the design:**
- One actor per call, with one FIFO mailbox (a single channel) carrying every input.
- The state hook only posts. A full mailbox ends the call (`crashed`).
- R1 to R8 as §3 describes. R4 is sent only for the engine-planned turn that the state event or report names, and only once.
- The turn-closure gate (§6), the closure backstop and the plan timeout with abandonment.
- G3: a timed-out answer closes with R3. `EventTimeout` is sent only for inactivity, and only from an awaiting state.
- G6: the engine is never told of silence.
- G8: a snapshot at every turn boundary, then `EventFault` and `Recover()`, with a per-call fault budget.
- The window: §9.1 limits, in memory only, published to `History`, discarded at the end.

**Where the implementation differs from the design, and why:**

| Design | Implemented | Why |
|---|---|---|
| `Speak(ctx, req)` | `Speak(req)`, plus `SpeakTurn(req)`, which also returns the speech's turn | The speech's lifetime is the session's and the turn timeout's; a caller context added nothing. `SpeakTurn` lets R4 recognise a barge-in on a clarification said on the engine's behalf |
| `SpeakRequest.Clip` (a pre-rendered announcement) | Not implemented | No approved announcement, so there is nothing to render |
| `CallLeg.CallID`, `Transfer` | Not in the port | Call forwarding (X4) is not approved. A `transfer` plan ends the call (`transferred`) |
| The opening question while the engine is in `greeting` | R2 is sent when the announcement completes; the opening question is the session's own prompt, spoken while the engine already listens | The design review's H1: an interrupted opening must not desynchronise the engine |
| Hosting in `services/go/session-orchestrator` | A library only, hosted nowhere | Hosting is an owner decision (§13 item 11) |
| The hardening allowlist | `voicesession` is in `go.work` (so `pr-go` builds, lints and race-tests it) but **not** in `hardening.yml` `AI_MODULES` | A guard test pins that list at 17 and requires its analysis to be re-checked before it changes. That is an owner and architecture step |

**Additions found necessary:**
- The pipeline stopping on its own ends the call (`pipeline_stopped`).
- An engine left neither speaking, awaiting nor ended (a `wait` plan) is returned to the caller: speech-complete first, then a fault and `Recover()`; failing both, the call ends.
- R3 that leaves the engine terminal ends the call.
- A lost utterance (plan timeout) is counted (`LostTurns`) and gets the apology prompt, if one is approved.

**Still not done (each needs a decision):** approved wording (G4/G5); legal review of the announcement; a telephony `CallLeg`; real providers (OD-17, OD-5, paid inference); the hardening-allowlist re-check; hosting.
