# ADR-0039 — Hosting the voice session orchestrator, and the in-process voice pipeline

- **Status:** **Proposed** (DRAFT, 2026-11-21). **High-risk:** it amends accepted ADRs (0002, 0004, 0005) and changes where audio and call state live. It has no effect on implementation until the owner accepts it after an independent human review (`docs/adr/README.md`, "High-risk decisions"). The owner approved drafting only: "Do not … treat the hosting ADR as finally accepted until the design is presented."
- **Number:** 0039. ADR-0038 is used on the backend security branch (`feat/m1-sec-backend`).
- **Supersedes:** nothing. **Amends, if accepted:**
  - ADR-0002 (service shape) and ADR-0005 (VAD in `media-relay`);
  - ADR-0004 (where carrier media lands);
  - the C4 container view (`docs/architecture/c4-container.md`).
- **Related:**
  - ADR-0011 (latency budget), ADR-0012 (privacy), ADR-0017 (voice service wiring);
  - [`docs/voice/ORCHESTRATOR-HOSTING.md`](../voice/ORCHESTRATOR-HOSTING.md), [`VA-5-SESSION-ORCHESTRATOR-DESIGN.md`](../voice/VA-5-SESSION-ORCHESTRATOR-DESIGN.md), [`CALL-CONTROL-CONTRACT.md`](../voice/CALL-CONTROL-CONTRACT.md).

## 1. Context

- **The library exists:** `packages/go/voicesession` (VA-5b, VA-6) is a tested per-call actor.
  - It drives the Go `voice.Pipeline` (recognition, generation and synthesis through provider ports, audio intelligence including VAD and barge-in) and the frozen conversation engine.
  - Telephony arrives through a `CallLeg` port. Call state is in memory for one call.
- **Nothing hosts it.** `services/go/session-orchestrator` is an empty scaffold ("No runners exist at Phase 2") on Go 1.23.
- **The architecture documents predate the Go voice stack:**
  - `c4-container.md:115-120`: "Go for the telephony plane, Python for the AI tier".
  - The orchestrator calls Python `asr-gateway`, `ai-orchestrator` and `tts-gateway` over the network, and keeps live state in Redis (:56, :89).
  - ADR-0005 (:79-80) puts VAD in `media-relay`.
  - Carrier media lands in `telephony-gateway` according to `c4-container.md:132-133`, but in `media-relay` according to ADR-0004 (:68-72).
- **The owner prefers `session-orchestrator` as the host** (2026-11-21) and asked for this ADR to settle four questions.

## 2. Problem statement

Where does a call's orchestration run, and where do its audio processing, speech detection, live state and carrier media live, so that:
- the latency and barge-in budgets (ADR-0011, ADR-0004) are met;
- the privacy invariants hold (ADR-0012; I7, I9);
- the documents agree?

## 3. Constraints

- **Barge-in:** "a single frame interval" from VAD to the output stopping, and no queue between them (ADR-0004:157-159; `voice-pipeline.md:149-150`).
- **Latency:** p50 ≤ 900 ms and p95 ≤ 1,500 ms end to end; orchestration hop 20/60 ms (ADR-0011:80-105).
- **Privacy:**
  - audio is never written to disk on the media path (I9, INV-VO-1);
  - events carry identifiers, not content (I7);
  - nothing records by default (ADR-0012 §5.2);
  - conversation context is per-call and in memory (owner, VA-5).
- **Draining:** stateful, long-lived sessions drain rather than terminate (`deployment.md:105,118-131`; ADR-0008 C5).
- **Coverage:** `session-orchestrator` is a critical module with a ≥ 90% coverage gate (`ARCHITECTURE_FREEZE.md:94-95`).
- **Frozen modules** (`telephony`, `media`, `speech`, `conversation`, …) are not changed.

## 4. Considered options

| | Host | AI processing | VAD and barge-in | Live call state |
|---|---|---|---|---|
| **A** | `session-orchestrator` | In-process Go pipeline; providers reached through `speech` ports (local or vendor) | In the orchestrator, beside the output writer | Process memory, one call per actor |
| B | `session-orchestrator` | Python AI-tier gateways over the network (as C4) | `media-relay` (as ADR-0005) | Redis (as C4) |
| C | `services/go/voice` | In-process | In-process | Memory |
| D | A new service | In-process | In-process | Memory |
| E | `media-relay` | In-process | In-process | Memory |

## 5. Decision (proposed)

**Option A.** For each of the four questions:

1. **In-process AI pipeline.**
   - `session-orchestrator` hosts `voicesession` and runs `voice.Pipeline` in-process.
   - Recognition, generation and synthesis go through the existing provider ports (`speech`, runtime `Generator`).
   - A provider may be local or a network vendor, behind the port. A Python AI-tier gateway may be added later as just another provider, without changing the orchestrator.
2. **Speech detection lives in the orchestrator.**
   - VAD, endpointing and barge-in run in-process, in `voice.Pipeline`'s audio intelligence, beside the output writer.
   - `media-relay` keeps transport: jitter buffering, transcoding and the internal audio bus. It does no VAD.
   - This amends ADR-0005's placement of VAD.
3. **Live call state is in memory, never in Redis.**
   - A call lives and ends in one process; nothing about it is shared between processes.
   - A process that dies ends its calls: no cross-process recovery, by design.
   - This keeps the caller's words in one process for the call's life (ADR-0012, VA-5 owner decision), at the cost of failover (§7).
   - Session affinity is therefore mandatory: the media for a call must reach the process that holds its actor.
4. **Carrier media ingress: `media-relay` (ADR-0004), not `telephony-gateway`.**
   - `telephony-gateway` keeps signalling (SIP, trunks, call admission, the single-active fence).
   - `media-relay` terminates the carrier media stream and feeds the orchestrator over the internal call-control stream (`CALL-CONTROL-CONTRACT.md` §4).
   - The `c4-container.md:132-133` statement is corrected to match.

## 6. Why this option was selected

- **Barge-in:** A is the only option that meets the one-frame budget without a network hop between VAD and the output writer. B's VAD-in-relay design puts a network hop and a queue between them.
- **Privacy:** A keeps the caller's words in one process, for one call, and nowhere else. B writes live call state to Redis.
- **The work exists:** A is what VA-1 to VA-6 built and tested, including the race-tested per-call actor. B would rebuild the orchestration around network gateways that do not exist.
- **The right host:**
  - C contradicts ADR-0017 §8 ("will not process audio").
  - D adds a seventeenth scaffold with no benefit over the service already named for the job.
  - E merges carrier transport with model calls, which ADR-0004 separates.

## 7. Trade-offs

- **Failover:** no failover for a live call; a crashed process ends its calls. This is mitigated by draining on deploy and per-process limits, accepting a lost call rather than replicated conversation state.
- **Placement:** the orchestrator becomes CPU- and memory-heavier: in-process audio intelligence, plus local models if any are chosen. Node sizing and HPA move to sessions per pod.
- **Language split:** it departs from the C4 "Python AI tier" split. Gateways remain possible behind the provider ports.

## 8. Alternatives rejected

- **B:** loses the barge-in budget, writes call state to Redis, and needs gateways that do not exist.
- **C:** reverses ADR-0017 §8.
- **D:** no gain.
- **E:** merges two responsibilities ADR-0004 separates.

## 9. Operational impact

- `session-orchestrator` runs in the `telephony` node group with:
  - a termination grace longer than the longest screening session;
  - PDBs;
  - HPA on active sessions, not CPU (`deployment.md`).
- Go 1.23 → 1.25 for the service, as `services/go/voice` did.
- A `Runner` that hosts one `voicesession.Session` per call.
- Health and readiness only; readiness goes false while draining.
- Session-aware routing from `media-relay` to the orchestrator pod that holds the call.

## 10. Security impact

- **Internal only:** the only public ingress is `edge-api` plus the CPaaS media exception, which lands in `media-relay`.
- **mTLS and IRSA** on the call-control stream (`trust-boundaries.md:76`). No service mesh has been chosen; that remains open.
- **No authentication middleware exists** (`middleware.go:1-4`). The service exposes no external API.
- **No content leaves the process:** no logs, events or stores carry words or audio (I7, I9, `voicesession` design).

## 11. Cost impact

- No new vendor.
- Compute moves from the hypothetical Python gateways to the orchestrator pods.
- Real model and provider costs remain separate approvals (OD-17, the LLM category).

## 12. Performance impact

- Removes the network hops between the orchestrator and recognition and synthesis for in-process or local providers.
- Barge-in stays in-process; the measured abort budget is 20 ms in `voice`.
- The orchestration hop (ADR-0011 hop 5) stays within one process.

## 13. Scalability impact

- Scales horizontally by sessions per pod.
- Sessions are independent actors with no shared state, so capacity is linear in pods.
- The bound per pod is CPU and memory for audio intelligence, plus any local models.

## 14. Migration strategy

None from production: nothing is deployed.

On acceptance, these steps follow, each separately approved:
1. Correct the C4 view and the ADR-0004 and ADR-0005 text by amendment records.
2. Upgrade the service to Go 1.25 and add a `Runner` with a fake `CallLeg`.
3. Move the call-control contract into `contracts/proto`, with code generation.
4. Build a `media-relay` adapter when telephony is authorised (P1-38, X4 and the carrier choice are blocked).

## 15. Risks

| Risk | Mitigation |
|---|---|
| A process crash drops live calls | Draining, PDBs, per-pod session limits; acceptable for screening |
| Session affinity is mis-routed | The call-control stream is per call and opened by `media-relay` to one pod, which holds it for the call's life |
| Heavier pods | HPA on sessions; local models only with approval |
| Architecture drift between docs | This ADR corrects C4, ADR-0004 and ADR-0005 together |

## 16. Future review trigger

Any of:
- a measured barge-in latency above one frame interval (20 ms p95) in staging;
- a requirement to survive a pod failure mid-call;
- the owner choosing network AI-tier gateways for recognition or synthesis;
- more than 5% of calls dropped by orchestrator restarts over 7 days in staging.

## 17. References

- `docs/voice/ORCHESTRATOR-HOSTING.md` (the evidence survey, 2026-11-21)
- `docs/architecture/c4-container.md`, `deployment.md`, `trust-boundaries.md`, `voice-pipeline.md`
- ADR-0002, 0004, 0005, 0008, 0011, 0012, 0017
- `packages/go/voicesession`; `docs/voice/CALL-CONTROL-CONTRACT.md`
