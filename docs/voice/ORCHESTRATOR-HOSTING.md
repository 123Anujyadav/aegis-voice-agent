# Where the voice session orchestrator should run

- **Status:** RECOMMENDATION for owner and architecture decision, 2026-11-21. Nothing is deployed, provisioned or wired.
- **The thing to host:** `packages/go/voicesession` (VA-5b, `451dc2f`, `0a513fe`).
  - One actor per call, driving `voice.Pipeline` (recognition, generation and synthesis in-process, through the provider registry) and the conversation engine.
  - Telephony arrives through a `CallLeg` port (`ports.go`), which has no implementation yet.
  - Its state is in memory and lives for one call.
- **Evidence:** a read-only survey of the repository on 2026-11-21. Citations are inline.

## 1. The candidates

| | A. `services/go/session-orchestrator` | B. `services/go/voice` | C. A new service | D. Inside `media-relay` |
|---|---|---|---|---|
| **Today** | Empty scaffold: "No runners exist at Phase 2" (`cmd/server/main.go:76-77`); imports only `platform`; `go 1.23.0` | Builds `voiceintel.Bridge`; "It does NOT construct a voice.Pipeline" (`main.go:11`); `go 1.25.0` | — | Scaffold; RTP/SRTP relay, jitter buffer, VAD front end (`main.go:3`) |
| **Its documented role** | "Call FSM · turn-taking · owns the latency budget" (`c4-container.md:31`); "the only service that sees a whole turn end to end" (:122-125); hop 5 in the latency budget (ADR-0011) | ADR-0017: it "will not process audio … A reader could mistake 'wired' for 'handling calls'" (:119-121); in no C4 or deployment view | — | "Owns an internal audio bus" (ADR-0004:77); "neither `session-orchestrator` nor the AI tier ever sees a provider frame format" (ADR-0004:77-80) |
| **Deployment fit** | The `telephony` node group: "Long-lived stateful sessions … long termination grace and PDBs" (`deployment.md:105`); "Draining, not terminating" (:118-131); ADR-0008 C5 | No node group assigned | Would need its own entry everywhere | Same node group, but a single process for media and AI |
| **Governance** | **Critical module: ≥ 90% coverage gate** (`ARCHITECTURE_FREEZE.md:94-95`); telephony plane (ADRs 0002, 0004); CODEOWNERS "telephony, architecture" (:71) | Ordinary service; already in hardening `AI_MODULES` | A new scaffold; adds operational surface | Critical module, and the wrong responsibility |
| **What it must change** | Go 1.23 → 1.25 (as `services/go/voice` did, `go.mod:3-4`); a Runner that hosts sessions; an architecture record (§3) | Reverse ADR-0017 §8's explicit "will not process audio" | Everything | Mixes RTP handling with model calls |

## 2. Recommendation: A, `services/go/session-orchestrator`, with an architecture decision record first

**Why A:**
- It is the service the architecture already names for exactly this job: call FSM, turn-taking, barge-in, timeouts and the latency budget (`main.go:3`, `c4-container.md:31,122-125`, the `sequence-diagrams.md:79-100` session start).
- It sits in the node group already designed for long-lived, drained sessions, which is what a call actor is.
- It is the boundary at which ADR-0002 made the contract "deliberately transport-agnostic" (:243-244). That matches the `CallLeg` port.
- B would reverse an accepted ADR's explicit statement. C adds a seventeenth scaffold for no gain. D merges media handling with model calls, against ADR-0004.

**Why not "just wire it in":** hosting `voicesession` there departs from three documented decisions. Each needs an explicit record (§3), not a silent change.

## 3. What has to be decided first (an ADR, owner and architecture sign-off)

ADRs are immutable once accepted, and changing one needs architecture sign-off (`.github/CODEOWNERS:100-101`; `ARCHITECTURE_FREEZE.md` §6). So a new ADR is required: "Hosting the voice session orchestrator, and the in-process voice pipeline". It must settle the following.

1. **In-process AI versus the Python AI tier.**
   - The C4 view has `session-orchestrator` calling Python `asr-gateway`, `ai-orchestrator` and `tts-gateway` over the network: "Go for the telephony plane, Python for the AI tier" (`c4-container.md:116-120`; the gateways themselves at :35-37, :62-72, :147-149).
   - `voicesession` runs Go `voice.Pipeline` in-process, which reaches providers through `speech` and the runtime dispatcher.
   - Either the ADR accepts in-process Go providers for this path, or the pipeline's provider ports are pointed at the gateways. The ports allow both.
2. **Where VAD and barge-in run.**
   - ADR-0005 (:79-80) puts VAD in `media-relay`, with the orchestrator deciding turn ends.
   - `voice.Pipeline` runs audio intelligence (VAD, endpoint, barge-in) in its own process.
   - ADR-0004 (:157-159) requires "a single frame interval" from VAD to the output stopping, with no queue between them. In-process meets this best; across a network hop it cannot.
   - Recommendation: record that VAD runs in the orchestrator, beside the output writer. `media-relay` keeps jitter buffering and transcoding.
3. **Live session state.**
   - The C4 view shows the orchestrator using Redis (`c4-container.md:56,89`).
   - `voicesession` deliberately keeps everything in memory for one call, and nothing outside it. That is the privacy property the owner approved.
   - The ADR should record that no call state goes to Redis. A crashed process loses its calls, which end; no recovery across processes is attempted. That makes session affinity mandatory: a call lives and dies in one process.
4. **Carrier media ingress.** The documents disagree:
   - `c4-container.md:132-133`: the CPaaS media WebSocket goes to `telephony-gateway`.
   - ADR-0004: it goes to `media-relay`.

   The `CallLeg` adapter's location depends on which is right.

## 4. Operational requirements (from the repository's own rules)

- **Draining:** a termination grace longer than the longest screening session, PDBs, and HPA on sessions or connections, not CPU (`deployment.md:118-131`, ADR-0008 C5).
- **Per-call isolation:** one `Session` per call, never reused; no shared mutable state between calls (already true in VA-5b).
- **Network:**
  - Internal only.
  - Only `edge-api` and the CPaaS media exception are public (`c4-container.md:131-133`).
  - mTLS between services with IRSA identity (`trust-boundaries.md:76`).
  - No service mesh has been chosen.
- **Authentication:**
  - The shared middleware does none ("the unverifying AuthMiddleware and RequireRole stubs were removed", `packages/go/middleware/middleware.go:1-4`).
  - The service exposes only health and readiness, and takes calls from the telephony plane over the internal bus. No external API.
- **Coverage:**
  - The critical-module gate is ≥ 90% (`ARCHITECTURE_FREEZE.md:93-96`).
  - `voicesession` is at 81.8%. The gate applies to the service, but the orchestrator logic is in the library, so its tests should be raised to 90% before it is wired.
- **CI:** the service is already in `go.work`. `voicesession` should join hardening (see [`CI-HARDENING-VOICESESSION.md`](CI-HARDENING-VOICESESSION.md)).
- **Contracts:** none exist for session orchestration, media streaming or call control (`contracts/proto` holds only common types). The `CallLeg` adapter needs one.

## 5. Decision requested

1. Approve hosting in `services/go/session-orchestrator`, subject to the ADR in §3.
2. Authorise drafting that ADR, as a proposal for architecture sign-off.
3. Until both are done: no wiring, no Runner, no deployment.
