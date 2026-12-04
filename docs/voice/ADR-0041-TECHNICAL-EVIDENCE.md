# ADR-0041: technical evidence and AI-prepared analysis (VA-10.6)

- **What this is:** the drafter's technical evidence for [ADR-0041](../adr/0041-voice-session-orchestrator-hosting.md) (**Proposed**), with an **AI-prepared analysis** of R1–R4, the freeze conflicts, and recommendations for O1–O3. It was prepared by Claude Code on 2026-12-04.
- **What this is not:**
  - It is **not** the independent human review: an AI system and the ADR's own drafter cannot give that review (`docs/adr/README.md`, "AI-performed reviews").
  - It does not accept the ADR or decide anything.
  - The reviewer should form their own view; the [handoff](../adr/reviews/0041-human-review-handoff.md) is the reviewer's packet.
- **Where the numbers come from:**
  - The figures for E1–E4 were measured locally: Windows, go1.26.5, without `-race`.
  - The same tests run in CI on every push to draft PR #327 (Linux, go1.26.11, with `-race`) and must pass there. CI asserts their bounds; it does not record the figures.
  - The evidence was added in the VA-10.6 commit on that PR.
- **How to read it:** §1 is evidence and findings. §2–§4 are AI-prepared opinion addressed to the owner; a reviewer should read them, if at all, after forming their own view.

## 1. Evidence inventory

| ID | Question it serves | Evidence | Result | Limits |
|---|---|---|---|---|
| **E1** | R2: barge-in with detection in the orchestrator | `voice/adr0041_evidence_test.go`, `TestEvidence_BargeInWithRealVoiceActivityDetection`. The **real** `audiointel.Session` sits behind the pipeline's Intelligence port; synthetic caller speech arrives while the agent speaks; 5 runs | Caller frames from speech start to detection: **3**. The synthetic speech's first frame is below the onset threshold, then `MinOnsetFrames` (2) confirm, and the queue is drained first so the count is exact. Onset latency **40 ms** of media time, upstream of the budget. Detection to controller return: **below clock resolution** (about 0.5–1 ms on the development machine). Frames of the interrupted turn that reached the sink after the interruption: **0** | No `media-relay`, carrier, real synthesiser, echo or real caller audio. Set-up frames are written every 2 ms; the interrupting speech is paced at 20 ms. A detection judged stale or refused is retried (at most 3 attempts, reported). The sink is in-process: frames already queued downstream are outside it (§2, R2) |
| **E2** | R1/I9: does the in-process path write caller audio to disk? | `providerconformance/diskguard`, a static guard called from `voice` and `voicesession` tests | `voicesession`: **no** file writes. `voice`: **one** listed exception, `providers/whispercli`, which is allowed exactly `os.MkdirTemp` and `os.OpenFile` (below). Within the guard's limits, any further disk write fails CI, including a second one in that file | Static: it sees `os` and `io/ioutil` write calls only, not writes by child processes, other modules, renamed or dot imports, `*os.File` or `*os.Root` methods once obtained, function values or syscalls (package documentation) |
| **E3** | R1: can one call's failure disturb another call in the same process? | `voicesession/adr0041_evidence_test.go`, `TestEvidence_AFailingCallDoesNotDisturbAnotherInTheSameManager` | Call A fails in synthesis until its fault budget ends it, while call B, interleaved with A's faults, answers three times with **0 faults**, ending `call_ended` | It covers provider **faults** (errors from ports). It does not cover panics; see the finding below |
| **E4** | R1: capacity ("heavier pods") | `TestEvidence_PerCallFootprintIsBoundedAndReleased`; existing `docs/audio-intelligence/PERFORMANCE.md` | Session layer: about **6 goroutines** and about **25 KB of heap per live, answered call** (20 calls; the test stand-ins are built before the baseline and excluded); every goroutine is released after hang-up. Audio intelligence: about **1.7 µs and 0 allocations per frame**, with no contention between sessions (existing benchmark) | Excludes models, synthesisers and recognisers, local or network. Their cost is the dominant unknown |
| E5 (existing) | All | CI on PR #327 | 13 workflows green at `40e6919`; `voicesession` coverage **92.6%**; race, fuzz and release gate green | — |
| E6 (existing) | R3/O3 | `TestManager_ShutdownDrainsThenCancels`, `SESSION-SERVICE-DESIGN.md` §5 | Live calls drain until the deadline and are then cancelled; every session ends before `Shutdown` returns | The deadline is the platform's 25 s `ShutdownTimeout` |

**Not producible locally, and not claimed:**
- real provider latency (recognition, model, synthesis);
- the internal relay hop;
- end-to-end barge-in through `media-relay` and the carrier;
- mTLS on the call-control stream;
- any staging measurement.

### Findings that came out of producing the evidence

1. **A Go panic is not contained to its call.** No production code in `voice` or `voicesession` recovers a panic. A panic in one call's pipeline, actor or in-process provider adapter therefore ends the process, and with it **every call on the pod**. (Elsewhere, `governance` recovers panics in its own policy evaluation.)
   - Provider faults are contained (E3).
   - Local binaries run as **one child process per stream**: `piper` and `whispercpp` call `process.New` in `Open*`, and `whispercli` calls it in `CloseSend`. A crashing binary is therefore a fault on its own stream only.

   This is evidence bearing on R1 question 2, and it is the main cost of in-process hosting.
2. **`whispercli` writes caller audio, and the caller's words, to disk.** The openai-whisper command-line adapter is batch only and reads a file:
   - it buffers each utterance in `utterance.wav` (mode 0600) inside a fresh `os.MkdirTemp` directory;
   - the child process it starts (`--output_dir`, `--output_format txt`) also writes the transcript as a text file there, which the static guard cannot see;
   - the directory is removed on `Close`, but **a process crash before `Close` leaves both files on disk**;
   - its own documentation calls it a development convenience, not a real-time recogniser.

   If R1 is accepted, an I9-equivalent rule for `session-orchestrator` would exclude it, or require the rule's owner sign-off.
3. **The call-control contract cannot cancel audio already handed downstream.** The draft wire form (`CALL-CONTROL-CONTRACT.md` §4) has no message that tells the telephony plane to discard queued agent audio. On a barge-in the orchestrator stops at once (E1), but frames already handed to `media-relay`'s egress stage and to the carrier leg still play. ADR-0011 hop 9 allocates 15/35 ms to that stage; its real buffer depth is unmeasured.

## 2. R1–R4 analysis (AI-prepared)

### R1: recognition, generation and synthesis in-process

- **For:**
  - no network hop between the orchestrator and local providers (ADR-0011 hops 4–8 lose their gateway hops);
  - the per-call actor is built and tested (coverage 92.6%, race-tested);
  - provider faults stay inside their call (E3);
  - local binaries are isolated per stream;
  - the orchestration footprint is small (E4).
- **Against:**
  - **panic blast radius** (finding 1): one defect in any call's in-process code ends every call on the pod;
  - the three separate services of the C4 view would confine such a defect to one tier;
  - pods grow by whatever models run locally (unmeasured);
  - `whispercli` writes audio to disk (finding 2).
- **"A gateway can be a provider later":** the ports exist (`PROVIDER-CONTRACTS.md`), so a network gateway is one more adapter. The migration cost is the contract itself: a network provider must meet the same bounds, retry and closed-stream rules, plus the ADR-0012 §5.4 residency gate.
- **What would change this analysis:**
  - a decision to contain panics per call (recover at the actor boundary and end the call as crashed), with its own risk of continuing after a corrupted state;
  - or a measured local-model cost that makes pods impractically large.

### R2: speech detection and barge-in in the orchestrator

- **For:**
  - with the real detector in the pipeline, the stop is effectively instant **inside the process**: detection to controller return is below clock resolution, and no interrupted frame reached the sink (E1);
  - no queue sits between detection and the in-process output (ADR-0004 §12's rule).
- **Against, and a gap the ADR does not discuss:**
  - ADR-0004 §12 measures "to our outbound frame stream stopping". With detection in the orchestrator, our stream stops at the orchestrator, but **frames already sent to `media-relay` keep playing** from its egress buffer (hop 9) and the carrier (finding 3). The caller hears the agent for those buffers' depth whichever option is chosen, unless the contract can flush them.
  - Under option B (detection in `media-relay`), `media-relay` could cut its own egress immediately and tell the orchestrator afterwards. So "only option A meets the budget" (ADR-0041 §6) holds for the orchestrator's stream, not necessarily for what the caller hears.
- **Open:** a "clear output" event on the call-control stream, and a staging measurement from caller speech to silence at the caller's handset.

### R3: live call state in memory only

- **For:**
  - caller words stay in one process for the call's life (an owner-approved privacy property);
  - the context window is bounded (6 exchanges, 4,000 characters, 1,000 per side);
  - nothing about a call is shared between processes;
  - E4 shows the state is released when the call ends.
- **Against:**
  - no failover: a crash or restart ends the call;
  - with finding 1, any panic does so for every call on the pod;
  - the shutdown rules conflict: the 25 s `ShutdownTimeout`, the 30 s session drain (`endingDrainLimit`), and `deployment.md:121` (termination grace longer than the longest session). Calls still live at the deadline are cancelled without a goodbye (E6). Whether that narrows I6 is the owner's call.
- **Open:** how session affinity behaves on a mis-routed reconnect or during a rolling deploy (not built: no `media-relay` adapter exists).

### R4: carrier media stays at `telephony-gateway`

- **For:** trust boundary B2 is unchanged:
  - one public media ingress;
  - SIP diversion validation (I10);
  - mutual-auth WSS;
  - rate limits and admission.

  This is the smaller security change.
- **Against:**
  - one more private hop, which ADR-0011 allocates no budget for;
  - an internal stream that needs its own authentication (B4: mTLS and workload identity) while no service mesh is chosen.
- **Evidence:** none can be produced locally; the relay and the adapter do not exist.

## 3. Freeze conflicts and possible resolution paths

ADR-0041 would change placements fixed by frozen ADR-0002, 0004, 0005, 0006, 0007 and 0011 (handoff §4). These are the paths the owner can choose between. This document chooses none.

| Path | What it means | For | Against |
|---|---|---|---|
| **P1. Partial supersession** | ADR-0041 names each superseded section; each frozen ADR's index row gets "superseded in part by ADR-0041" (the ADR-0010 §5(a) / ADR-0035 precedent); C4 and the frozen ADRs' diagrams change in the same pull request (rule 4) | Satisfies rules 1 and 4 as written; has a precedent | Rule 2 still asks for a fired trigger |
| **P2. Hold as an RFC until a trigger fires** | ADR-0041 stays Proposed; the concern is recorded; work that depends on it waits | Satisfies rule 2 literally | No listed trigger can fire without production or staging traffic, which itself needs a host: the work is blocked indefinitely. Candidate triggers are ADR-0011's "on-device or co-located inference becomes viable" and ADR-0007's "barge-in cancellation latency p95 exceeds one frame". Neither is observed |
| **P3. An owner ruling under rule 6** | The owner records that the documents' contradiction (ADR-0004 against B2) and the built pipeline justify proceeding without a fired trigger, then follows P1's form | Unblocks the work with an explicit, recorded reason | Whether rule 6 may override rule 2 is itself a reading of the rules only the owner can make; it should be recorded as such |

**Invariants under any path (rule 5):**
- **I6:** does cancelling calls at the shutdown deadline narrow it?
- **I9:** extend it to `session-orchestrator`, which excludes `whispercli` from production, or record why not.

Each needs the owner's recorded sign-off if the answer is yes.

## 4. O1–O3: AI-prepared recommendations (advice, not decisions)

These recommendations are offered only for after the independent review, and every one is the owner's to take or reject.

- **O1, per decision:**
  - **R1:** accept only with a recorded decision on panic containment (finding 1) and on `whispercli` (finding 2: excluded from production, or an I9 sign-off).
  - **R2:** accept with two conditions: a "clear output" event in the call-control contract (finding 3), and a staging measurement of caller speech to silence at the handset before go-live.
  - **R3:** accept with O3's shutdown settings.
  - **R4:** accept with mTLS or workload identity on the internal relay as a go-live condition, and an ADR-0011 hop allocation for it.
- **O2a / O2b:** authorise only after O1; they are blocked by it anyway.
- **O2c:** P1's form (partial supersession, diagrams in the same pull request), whichever of P1 or P3 is chosen for rule 2.
- **O3:**
  - set `ShutdownTimeout` above the 30 s session drain now, which is cheap and removes the 25/30 s conflict;
  - align the pod's termination grace with measured call length once data exists;
  - decide explicitly whether cancellation at the deadline is within I6.
