# ADR-0041: independent human review handoff (R1–R4)

- **ADR:** [0041 — Hosting the voice session orchestrator, and the in-process voice pipeline](../0041-voice-session-orchestrator-hosting.md). **Status: Proposed.** It stays Proposed until the review below is recorded and the owner decides (O1–O3, [decision summary](../../voice/ADR-0041-DECISION-SUMMARY.md)).
- **Why a human review:** the decision is high-risk under [`docs/adr/README.md`](../README.md): it amends accepted ADRs (0002, 0004, 0005) and changes where audio and live call state live.
- **Who may review:** a person who is **neither the repository owner nor a drafter** (the ADR was drafted by Claude Code, so an AI review does not count), with working knowledge of real-time media systems and service security. Their verdict is advice to the owner; it does not accept the ADR.
- **What this packet is:** an AI-prepared handoff. It points to the evidence and asks the questions; it does **not** answer them on the reviewer's behalf.

## 1. What to review, exactly

| Item | Where |
|---|---|
| The ADR text | `docs/adr/0041-voice-session-orchestrator-hosting.md`, last changed in commit `a87fdec` |
| The pipeline it would host | `packages/go/voice` (in-process recognition, generation, synthesis; VAD and barge-in) |
| The call actor it would host | `packages/go/voicesession` (one actor per call; context window in memory only) |
| The call-control contract (draft) | `docs/voice/CALL-CONTROL-CONTRACT.md` §4 |
| The documents it amends | ADR-0002, ADR-0004 (:68-72), ADR-0005 (:79-80), `docs/architecture/c4-container.md` (:52, :92, :115-130) |
| What stays unchanged | Trust boundary B2, `docs/architecture/trust-boundaries.md:74` |

**Access:** the work is on the local branch `feat/p3-va-callflow-harness` and has **not been pushed**. Giving a reviewer access needs the owner's separate approval (a push or an exported bundle of the exact commit). The reviewer records the commit SHA they reviewed; a later change to the ADR needs a fresh look at the changed parts.

## 2. Pre-reading (about two hours)

1. The ADR in full (§1–§17).
2. ADR-0004 and ADR-0005 (the amended placements), ADR-0011 (latency budget), ADR-0012 (residency and privacy).
3. `docs/voice/ADR-0041-DECISION-SUMMARY.md` §3: the conflicting documents as they stand.
4. `docs/voice/PROVIDER-CONTRACTS.md`: what the in-process pipeline relies on from providers.

## 3. The four decisions and the questions for the reviewer

### R1. The AI pipeline runs in-process in `session-orchestrator`

- **Proposed:** recognition, generation and synthesis run inside the orchestrator process through provider ports; a Python AI-tier gateway may later be added as one more provider.
- **Amends:** the C4 container view (`c4-container.md:115-120`, three networked Python gateways) and ADR-0002's service shape.
- **Evidence:** `voice` pipeline and `voicesession` tests (deterministic stand-ins; no real provider has run); `providerconformance` integration profile.
- **Questions:**
  1. Is a single process holding audio, transcripts and model output for a call an acceptable blast radius, compared with three separated services?
  2. Does in-process hosting make any provider's failure (a crash in a local model binary, a memory leak) able to take down unrelated calls in the same pod? Are the process-isolation measures for local binaries (`voice/providers/process`) sufficient?
  3. Is "a gateway can be a provider later" a real escape hatch, or does it hide a migration cost?

### R2. Speech detection and barge-in run in the orchestrator

- **Proposed:** VAD, endpointing and barge-in run in-process beside the output writer; `media-relay` does transport only.
- **Amends:** ADR-0005 (:79-80), which places VAD in `media-relay`.
- **Evidence:** barge-in tests in `voice/bargein_test.go` (the 20 ms abort budget is the only latency measured locally); VA-8 race tests (`voice/races_va8_test.go`).
- **Questions:**
  1. Is the 20 ms barge-in budget credible only with detection beside the writer, as the ADR argues, or would a network hop from `media-relay` meet it?
  2. Does removing VAD from `media-relay` lose anything `media-relay` needed it for (for example, silence suppression on the internal bus)?

### R3. Live call state in process memory only, never Redis

- **Proposed:** a call lives and ends in one process; a crashed process ends its calls; no cross-process failover.
- **Changes:** `c4-container.md:52, :92` (Redis for live state).
- **Evidence:** the context window is in memory, bounded (6 exchanges, 4,000, 1,000 per side) and never stored or logged (`voicesession/window.go`); the owner approved this privacy property for VA-5.
- **Questions:**
  1. Is "a pod crash drops its calls" acceptable for call screening, and are the mitigations (draining, PDBs, per-pod limits) enough?
  2. Is the revisit trigger (a requirement to survive a pod failure, or > 5% of calls dropped by restarts over 7 days) the right one?
  3. Does session affinity (the per-call stream from `media-relay` to one pod) have failure modes the ADR misses: a mis-routed reconnect, a split brain during a rolling deploy?

### R4. Carrier media keeps entering at `telephony-gateway` (B2 unchanged)

- **Proposed:** the public media ingress stays at `telephony-gateway`, which relays admitted media over the private network to `media-relay`; ADR-0004's "the provider opens a WebSocket to `media-relay`" is the text amended.
- **Evidence:** `trust-boundaries.md:74` (B2); the ADR's §8 rejection of moving the ingress.
- **Questions:**
  1. Is B2 genuinely unchanged, including SIP diversion validation, mutually authenticated WSS, rate limits and admission control?
  2. Does the internal relay hop need its own authentication (mTLS or workload identity)? No service mesh has been chosen; is that a blocker for acceptance or for go-live only?
  3. Is one extra private hop inside ADR-0011's carrier-to-gateway budget (25 ms p50 / 60 ms p95) realistic?

## 4. Cross-cutting checks

- **Privacy:** caller words live only in the call's process memory; nothing is recorded, persisted or logged (no audio recording, no caller-content logging). Does the hosting decision preserve this everywhere, including crash dumps and profiles?
- **Residency:** does in-process hosting change where caller audio is processed relative to ADR-0012 when a provider is a network vendor?
- **Operability:** can an operator see a call's health without seeing its content (metrics carry reasons and counts only)?
- **Reversibility:** if R1–R3 prove wrong in staging, what does undoing them cost?

## 5. Verdict record (one per decision)

```
Reviewer:            <name, role>        Independent of owner and drafters: yes / no
Commit reviewed:     <sha>               Date: <yyyy-mm-dd>
R1 in-process pipeline:        Approve | Approve with conditions | Reject
   Conditions / reasons:
R2 VAD and barge-in placement: Approve | Approve with conditions | Reject
   Conditions / reasons:
R3 in-memory live state:       Approve | Approve with conditions | Reject
   Conditions / reasons:
R4 media ingress (B2):         Approve | Approve with conditions | Reject
   Conditions / reasons:
Cross-cutting concerns:
Recommendation to the owner:
```

The verdict is recorded in this directory as `0041-review-<date>.md`, at the reviewed commit, and linked from the ADR index row. Only then does the owner take O1–O3.
