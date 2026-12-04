# ADR-0041: independent human review handoff (R1–R4)

- **ADR:** [0041: Hosting the voice session orchestrator, and the in-process voice pipeline](../0041-voice-session-orchestrator-hosting.md). **Status: Proposed.** It stays Proposed until this review is recorded and the owner decides O1–O3 ([decision summary](../../voice/ADR-0041-DECISION-SUMMARY.md), [decision record](../../voice/ADR-0041-O1-O3-DECISION-RECORD.md)).
- **Order, which is not optional:** the reviewer completes R1–R4 (§6 and §8) first. Only then does the owner take O1–O3. The reviewer advises; the reviewer's verdict does not accept the ADR.
- **Why a human review:** the decision is high-risk under [`docs/adr/README.md`](../README.md), "High-risk decisions":
  - it would change frozen, accepted ADRs (§3 and §4 below);
  - it changes where audio and live call state live;
  - it touches personal-data processing (ADR-0012).
- **Who may review:** a person, not an AI system, who is **neither the repository owner nor a drafter**. The ADR and this packet were drafted by Claude Code, so no AI review counts. The reviewer needs working knowledge of real-time media systems and service security (`ARCHITECTURE_FREEZE.md` §6.1, rule 8).
- **What this packet is:** an AI-prepared handoff. It points to the evidence and asks the questions. It does **not** answer them on the reviewer's behalf, and it does not assume that changing a frozen ADR is permitted.

## 1. What to review, exactly

| Item | Where |
|---|---|
| The ADR text | `docs/adr/0041-voice-session-orchestrator-hosting.md` |
| The pipeline it would host | `packages/go/voice` (in-process recognition, generation and synthesis through provider ports; VAD and barge-in) |
| The call actor it would host | `packages/go/voicesession` (one actor per call; the context window lives in memory only, `voicesession/window.go:28`) |
| The call-control contract (draft) | `docs/voice/CALL-CONTROL-CONTRACT.md` §4 |
| Frozen records it would change | §4 below: ADR-0002, 0004, 0005, 0006, 0007, 0011 and the C4 container view |
| What it keeps unchanged | Trust boundary B2, `docs/architecture/trust-boundaries.md:74` |

- **Access and version:** the work is on the branch `feat/p3-va-callflow-harness`. It was pushed on 2026-12-04 and is open as **draft pull request #327** (base `main`).
- **Access needs the owner's approval:** giving a reviewer access to the repository needs the owner's separate approval. This packet invites no one.
- **Record the exact commit:** the reviewer reviews the pull request's head commit and records its full SHA (§8). A later change to the ADR needs a fresh look at the changed parts.

## 2. Evidence, and its limits

**Available evidence:**
- **CI:** on PR #327 at `40e6919dd1e2d19f9c1513eb16b62cede29e9064`, all 13 triggered workflows passed on their first attempt:
  - `pr-go`: 159 jobs, including standalone builds of all 53 Go modules;
  - `hardening`: race, coverage, fuzz and release gate;
  - `workflow-lint`, `pr-python`, `pr-security`, `ci.yml`;
  - `ci-gate`: PASS.
- **Coverage:** `voicesession` statement coverage is **92.6% at `40e6919`**, measured locally and in the CI hardening Coverage job (run 47257790346). The critical-module gate is ≥ 90% (`ARCHITECTURE_FREEZE.md:93-96`).
- **Deterministic tests:**
  - `voice` and `voicesession`: call flows, faults, recovery, races;
  - the `providerconformance` integration profile;
  - VA-8 race tests (`voice/races_va8_test.go`).
- **VA-10.6 evidence tests**, run in CI, with their results and limits in [`ADR-0041-TECHNICAL-EVIDENCE.md`](../../voice/ADR-0041-TECHNICAL-EVIDENCE.md) (AI-prepared; not a review):
  - **E1:** barge-in with the real voice-activity detector inside the pipeline;
  - **E2:** a static no-disk-write guard;
  - **E3:** one failing call next to a healthy call in one `Manager`;
  - **E4:** per-call footprint.
- **Three findings from producing that evidence**, each also in that document:
  - a Go panic in any call ends every call on the pod;
  - the `whispercli` adapter buffers caller audio, and its transcript, in temporary files;
  - the call-control contract has no way to discard agent audio already handed downstream.

**Limits the reviewer must weigh:**
1. **No real speech-recognition, language-model or speech-synthesis provider has ever run.** Every test uses deterministic stand-ins; real-provider tests are behind an opt-in that CI never sets (`docs/voice/TEST-SAFETY.md`).
2. **Barge-in: only the in-process part has been measured, locally, with stand-in providers.**
   - What it covers: detection to the controller returning. `TestBargeIn_MeasuresOrchestrationLatency` in `voice` measures it, as does `TestBargeIn_LatencyIsWithinFrozenBudget` in `speech` (`docs/speech/BARGE_IN.md:98-114`).
   - The result: below clock resolution, about 1 ms.
   - E1 adds the real detector: 40 ms onset (upstream of the budget) and no interrupted frame reaching the in-process sink.
   - **The 20 ms end-to-end budget has NOT been measured.** That budget runs from VAD detecting caller speech to the outbound frames stopping (ADR-0004:205-207, ADR-0011:59 and :83), and includes real detection, `media-relay` and the carrier leg.
3. **The internal relay hop (`telephony-gateway` → `media-relay`) is unmeasured,** and ADR-0011's hop table (:90-102) allocates it no hop of its own.
4. **No staging validation exists.** Staging P1-38 is NO-GO.

## 3. Architecture freeze governance (`ARCHITECTURE_FREEZE.md` §6)

ADR-0001 to ADR-0012 are **frozen** (`ARCHITECTURE_FREEZE.md:12-15`). ADR-0041 would change the placements made by six of them (§4). The freeze is "a procedural gate, not a prohibition" (§6, :119-121), but its rules apply. This packet does **not** assume that an amendment is automatically permitted.

| Rule (`ARCHITECTURE_FREEZE.md`) | What it says | How ADR-0041 stands today | Question for the reviewer and the owner |
|---|---|---|---|
| **Rule 1** (:140) | Never edit an accepted ADR; supersede it | ADR-0041 says "Supersedes: nothing" and proposes changing the frozen ADRs' text after acceptance (§14 step 1). The repository's precedent is partial supersession recorded in the index: ADR-0010 §5(a), "superseded for M1 only" by ADR-0035 (`docs/adr/README.md:26`) | Should ADR-0041 be a partial superseding ADR, naming each superseded section, rather than an "amendment"? |
| **Rule 2** (:142-144) | Every ADR has an observable review trigger; if it has not fired, the decision stays (the concern becomes an RFC) | No trigger listed in §16 of ADR-0002, 0004, 0005, 0006, 0007 or 0011 has been **observed** to fire: nothing runs in production or staging. ADR-0041's case rests instead on the documents contradicting each other (ADR-0004 against B2) and on the built Go pipeline | Has a trigger fired, with observable evidence? If not, is ADR-0041 an RFC until one does, or does the owner rule otherwise under rule 6 (:185)? Whether rule 6 may override rule 2 is the owner's reading to make and record |
| **Rule 4** (:146-147) | Diagrams update in the same pull request as the decision | The C4 view (`c4-container.md`) is not changed. ADR-0041 §14 defers the changes to after acceptance | Must the C4 and ADR changes land in the same pull request as acceptance (O2c)? |
| **Rule 5** (:148-150), read with §6.1 | A narrowed invariant needs the owner's explicit sign-off, per invariant; a change to an invariant is always high-risk | I6 and I9 are touched (§7) | Does R3 or O3 narrow I6? Does R1 require extending I9? Each "yes" needs a recorded owner sign-off |
| Rules 6–8 (§6.1, :157-) | Only the owner accepts, supersedes or amends an ADR; a high-risk decision needs this independent human review first | This packet | — |

## 4. Every potentially affected record, and what would change

The reviewer should decide which of these ADR-0041 actually changes. The owner then settles the scope in O1 and O2c.

| Record | Current placement (frozen text) | Under ADR-0041 (proposed) |
|---|---|---|
| **ADR-0002** | Telephony plane as separate Go services sized on concurrent sessions (§13, :222-226); the `session-orchestrator` contract is transport-agnostic "so that an audio source change does not reach the AI tier" (§14, :242-244), which presumes a separate AI tier | The services stay separate, but there is no separate AI tier: recognition, generation and synthesis run inside `session-orchestrator` (R1). No specific ADR-0002 sentence is cited by ADR-0041 as amended; the reviewer should identify it, if any |
| **ADR-0004** | The carrier "provider opens a WebSocket to `media-relay`" (:66-69); barge-in "from VAD detecting caller speech to our outbound frame stream stopping must be a single frame interval" (§12, :205-207) | Carrier media enters at `telephony-gateway` (B2) and is relayed internally to `media-relay` (R4). The barge-in path stays one frame, now inside the orchestrator (R2) |
| **ADR-0005** | `asr-gateway` hosts the `Recogniser` port (:14, :76-77); `media-relay` runs VAD and `session-orchestrator` decides turn end (:79-80) | Recognition through the `speech` STT port inside the orchestrator (R1). VAD and endpointing in the orchestrator (R2) |
| **ADR-0006** | `ai-orchestrator` (Python, `services/python/ai-orchestrator`) decides what the agent says (:14, :322) | Generation through the runtime `Generator` port inside the orchestrator. Routing policy placement is not decided by ADR-0041 (R1) |
| **ADR-0007** | A routed, multi-provider `tts-gateway` (:14, :67-68) | Synthesis through the `speech` TTS port inside the orchestrator (R1) |
| **ADR-0011** | Hop owners (:90-102): hop 1 endpointing `media-relay`; hop 4 `asr-gateway`; hop 5 `session-orchestrator`/`ai-orchestrator`; hops 6–7 `ai-orchestrator`; hop 8 `tts-gateway` | Hops 1, 4, 5, 6, 7 and 8 are owned by `session-orchestrator`, or by a provider behind its ports. Hops 2, 3, 9 and 10 are unchanged. **The internal relay hop has no allocation** |
| **C4 container view** | Python `asr-gateway`, `ai-orchestrator`, `tts-gateway` (`c4-container.md:35-37`, :62-72, :147-149); "Go for the telephony plane, Python for the AI tier" (:116-120); Redis for live session state (:52, :92); CPaaS media into `telephony-gateway` (:129-130) | No Python AI tier in the call path. No Redis for live call state (R3). Media ingress unchanged |
| ADR-0012 (not changed, but constrains) | Opt-in transcript and audio retention (:94-95); persistence is a policy-gated act by `transcript-service` (§5.2, :103-111); residency default India with a four-condition exception (§5.4, :130-145) | See §7 |
| ADR-0017 (no conflict) | `services/go/voice` "will not process audio" (Decision §8, :92; Consequences :119-121) | `session-orchestrator` hosts calls |

## 5. Pre-reading (about three hours)

1. ADR-0041 in full, including the Approval record section.
2. The frozen ADRs it touches:
   - ADR-0002 (§10, §13, §14);
   - ADR-0004 (§5, §9, §10, §12);
   - ADR-0005;
   - ADR-0006 (§1, §5);
   - ADR-0007 (§1, §5);
   - ADR-0011 (§5.1, §5.2, §16).
3. ADR-0012 (§5.2–§5.4) and ADR-0017 (Decision §8).
4. `ARCHITECTURE_FREEZE.md` §3 (invariants, :56-76) and §6 with §6.1 (:119 onward).
5. `docs/architecture/deployment.md`:
   - :99-112, node groups (the `telephony` group, :105);
   - :114-133, the deployment property that matters most (termination grace, :121).
6. `docs/voice/SESSION-SERVICE-DESIGN.md` §5 (service shutdown with live calls, :86-102).
7. `docs/voice/ADR-0041-DECISION-SUMMARY.md` §3 (the conflicting documents) and `docs/voice/PROVIDER-CONTRACTS.md` (§4 latency budgets).
8. `docs/voice/ADR-0041-TECHNICAL-EVIDENCE.md` §1: the drafter's evidence and findings, to weigh rather than adopt. Its §2–§4 are AI-prepared opinion addressed to the owner: read them, if at all, after forming your own view.
9. Draft pull request #327 and its CI results (§2).

## 6. The four decisions and the questions for the reviewer

### R1. Recognition, generation and synthesis run in-process in `session-orchestrator`

- **Proposed:** all three run inside the orchestrator process through provider ports. A Python AI-tier gateway may later be added as one more provider.
- **Would change:** the C4 container view and the placements in ADR-0002, 0005, 0006, 0007 and ADR-0011's hop owners (§4).
- **Evidence:** `voice` and `voicesession` tests with deterministic stand-ins; the `providerconformance` integration profile. **No real provider has run** (§2).
- **Questions:**
  1. One process holds a call's audio, transcripts and model output. Is that blast radius acceptable, compared with three separated services?
  2. Can a provider failure (a crashing local model binary, a memory leak) take down unrelated calls in the same pod? Is the child-process isolation for local binaries (`voice/providers/process`) sufficient?
  3. Is "a gateway can be a provider later" a real way back, or does it hide a migration cost?
  4. Which of ADR-0005, 0006, 0007 and 0011 does R1 actually change (§4)?
  5. Should an I9-style rule ("never writes audio to disk") now bind `session-orchestrator`, including crash dumps and profiles (§7)? Note that the `whispercli` adapter writes temporary audio and transcript files today (E2).
  6. No code in `voice` or `voicesession` recovers a Go panic, so a panic in any one call ends every call on the pod; provider faults are contained (E3). Should panics be contained per call, and at what risk?

### R2. Speech detection and barge-in run in the orchestrator

- **Proposed:** VAD, endpointing and barge-in run in-process beside the output writer; `media-relay` does transport only.
- **Would change:** ADR-0005 (:79-80) and the owner of ADR-0011 hop 1.
- **Evidence:** barge-in correctness tests (`voice/bargein_test.go`) and race tests (`voice/races_va8_test.go`). **Only the orchestration step has been measured; the 20 ms end-to-end budget has not been** (§2).
- **Questions:**
  1. Is the 20 ms budget (VAD detection to the outbound frames stopping) credible only with detection beside the writer, as the ADR argues, or would a network hop from `media-relay` meet it?
  2. Does removing VAD from `media-relay` lose anything it needed VAD for, for example silence suppression on the internal bus?
  3. Is ADR-0041 §16's staging trigger (barge-in above 20 ms p95) an adequate safeguard while the budget is unmeasured?
  4. The orchestrator stops its own output at once (E1), but the draft call-control contract has no event to discard agent audio already queued in `media-relay`'s egress (hop 9) or the carrier. Does ADR-0004 §12's "outbound frame stream stopping" refer to the orchestrator's stream or to what the caller hears? Is a "clear output" event required?

### R3. Live call state in process memory only, never Redis

- **Proposed:** a call lives and ends in one process; a crashed process ends its calls; there is no cross-process failover.
- **Would change:** `c4-container.md:52`, :92 (Redis for live state).
- **Evidence:** the context window is in memory, bounded (6 exchanges, 4,000 characters, 1,000 per side) and never stored or logged (`voicesession/window.go:28`); the owner approved this privacy property for VA-5.
- **Questions:**
  1. Is "a pod crash drops its calls" acceptable for call screening? Are the mitigations (draining, PDBs, per-pod limits) enough?
  2. A rolling deploy cancels calls still live at the shutdown deadline (§7, shutdown). Does that narrow I6?
  3. Is the revisit trigger right (a requirement to survive a pod failure, or more than 5% of calls dropped by restarts over 7 days)?
  4. Does session affinity (the per-call stream from `media-relay` to one pod) have failure modes the ADR misses, such as a mis-routed reconnect or split brain during a rolling deploy?
  5. How does ADR-0012's opt-in transcript retention work if no caller content leaves the process (§7)?

### R4. Carrier media keeps entering at `telephony-gateway` (B2 unchanged)

- **Proposed:** the public media ingress stays at `telephony-gateway`, which relays admitted media over the private network to `media-relay`.
- **Would change:** ADR-0004's "the provider opens a WebSocket to `media-relay`" (:66-69).
- **Evidence:** `trust-boundaries.md:74` (B2); ADR-0041 §8's rejection of moving the ingress.
- **Questions:**
  1. Is B2 genuinely unchanged: SIP diversion validation (I10; ADR-0002 §10, :177-181), mutually authenticated WSS, rate limits and admission control?
  2. Does the internal relay hop need its own authentication, mTLS or workload identity (B4, `trust-boundaries.md:76`)? No service mesh has been chosen. Is that a blocker for acceptance, or only for go-live?
  3. Which ADR-0011 hop owns the internal relay? ADR-0041 places it "inside hops 2 and 10", which belong to the carrier and `telephony-gateway` (25 ms p50 / 60 ms p95). Is that realistic, or does it need its own allocation?

## 7. Invariants and cross-cutting checks

- **I6, services drain before terminating** (`ARCHITECTURE_FREEZE.md:68`; ADR-0004 §9, :146-152: "killing a pod drops live calls").
  - The `voicesession` `Manager` drains: no new calls; live calls continue until the shutdown deadline, then are cancelled (`SESSION-SERVICE-DESIGN.md` §5).
  - The platform's `ShutdownTimeout` default is **25 s** (`packages/go/platform/config.go:341`).
  - A session's own drain is bounded at **30 s** (`endingDrainLimit`, `packages/go/voicesession/session.go:44`). That can exceed the 25 s budget, after which the platform exits regardless.
  - `deployment.md:121` and ADR-0041 §9 require a **termination grace longer than the longest screening session**. ADR-0002 §13 (:222) calls sessions "tens of seconds each"; `SESSION-SERVICE-DESIGN.md` §5 says a screening call "lasts minutes". Either way, a session can outlive the 25 s deadline.
  - Question: is cancelling calls at 25 s a narrowing of I6 (needs the owner's sign-off, rule 5) or within it?
- **I9, `media-relay` never writes audio to disk** (`ARCHITECTURE_FREEZE.md:71`; ADR-0004 §10, :169-172). It binds only `media-relay`, while R1 and R2 move audio processing into `session-orchestrator`. Does the protection need extending, including crash dumps, core files and profiles?
- **ADR-0012, retention:**
  - Transcript retention is **opt-in**, and audio retention is opt-in and off by default (:94-95). Persistence is a policy-gated act by `transcript-service` (§5.2, :103-111).
  - ADR-0041 and `voicesession` keep caller words in one process and emit none. Is that compatible with a future opt-in transcript path, and where would that path take its text from?
  - Today nothing is recorded, persisted or logged. No recording exists, so none may be claimed.
- **ADR-0012, residency, and I2** (`ARCHITECTURE_FREEZE.md:64`; ADR-0012 §5.4, :130-145). When a provider behind a port is a network vendor outside India, the four-condition consent gate applies. Does in-process hosting change where, or how, that gate is enforced?
- **Internal relay authentication and latency:** see R4, questions 2 and 3.
- **Operability:** can an operator see a call's health without seeing its content? The metrics carry reasons and counts only (`docs/voice/OBSERVABILITY.md`).
- **Reversibility:** if R1–R3 prove wrong in staging, what does undoing them cost?

## 8. Verdict record (one per decision)

Record the verdict in **either** of these ways, under the reviewer's own identity (`docs/adr/README.md`, "What counts as an independent human review"):
- **(a) A review file** in this directory, `docs/adr/reviews/0041-review-<yyyy-mm-dd>.md`, at the reviewed commit, linked from the ADR index row. The reviewer either commits it, with access the owner approves, or supplies it to the owner to commit unchanged.
- **(b) A GitHub pull-request review** on draft PR #327, with the block below in its body. The owner then links it from the ADR's Approval record.

```
Reviewer:            <name, role, GitHub account>
Independence:        not the repository owner; did not draft or co-draft ADR-0041: yes / no
Commit reviewed:     <full 40-character SHA>          Date: <yyyy-mm-dd>
R1 in-process recognition, generation, synthesis:  Approve | Approve with conditions | Reject
   Conditions / reasons:
   Records R1 changes (ADR-0002 / 0005 / 0006 / 0007 / 0011 / C4):
R2 VAD and barge-in placement:                     Approve | Approve with conditions | Reject
   Conditions / reasons:
R3 in-memory live state, no failover:              Approve | Approve with conditions | Reject
   Conditions / reasons:
R4 media ingress (B2) and internal relay:          Approve | Approve with conditions | Reject
   Conditions / reasons:
Freeze governance (§3: rule 1 form, rule 2 trigger, rule 4 diagrams, rule 5 invariants):
Invariants (§7: I6, I9, I2) and ADR-0012:
Evidence limits (§2) accepted for acceptance / required before acceptance:
Recommendation to the owner:
```

Only after this is recorded does the owner take O1–O3, in the [decision record](../../voice/ADR-0041-O1-O3-DECISION-RECORD.md).
