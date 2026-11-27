# ADR-0041: decision summary

- **Status:** [ADR-0041](../adr/0041-voice-session-orchestrator-hosting.md) is **Proposed** and stays Proposed. Nothing is implemented, placed or deployed on the strength of it. No accepted ADR is amended and no trust boundary is changed (owner, 2026-11-21, VA-7 §5).
- **Classification:** high-risk under `docs/adr/README.md`, because it would amend accepted ADRs and change where audio and call state live. It therefore needs **both** an independent human review and the owner's acceptance.

## 1. Decisions needing an independent human review

The reviewer must be a person who is neither the owner nor the drafter, reviewing an exact commit.

| # | Decision (ADR-0041 §5) | Why it needs review |
|---|---|---|
| R1 | Run the AI pipeline (recognition, generation, synthesis through provider ports) **in-process** in `session-orchestrator`, not as Python AI-tier gateways | Amends the C4 container view and ADR-0002's service shape |
| R2 | **Speech detection and barge-in run in the orchestrator**, beside the output writer; `media-relay` does no VAD | Amends ADR-0005's placement of VAD |
| R3 | **Live call state in process memory only, never Redis**; a crashed process ends its calls (no cross-process failover) | Changes where call state lives; a deliberate availability trade-off for privacy |
| R4 | Carrier media **keeps entering at `telephony-gateway`** (trust boundary B2 unchanged) and is relayed to `media-relay`; ADR-0004's "WebSocket to `media-relay`" is the text amended | Amends ADR-0004, though it deliberately does not move a trust boundary |

## 2. Decisions needing the owner's acceptance

The owner accepts only after the review in §1:

- **O1:** accept ADR-0041 as a whole, or with conditions (any of R1–R4 may be rejected separately).
- **O2:** authorise the follow-on work, each item separately:
  - the service's Go 1.25 upgrade and a `Runner`;
  - the call-control contract moving into `contracts/proto` with code generation;
  - the amendment records for C4, ADR-0004 and ADR-0005.
- **O3:** accept the failover trade-off in R3 for screening calls. The trigger to revisit is a requirement to survive a pod failure mid-call, or more than 5% of calls dropped by restarts.

## 3. Conflicting architecture documents (as they stand)

| Topic | Says one thing | Says another | ADR-0041 proposes |
|---|---|---|---|
| Where carrier media lands | `c4-container.md:129-130` and `trust-boundaries.md:74` (B2): CPaaS media into `telephony-gateway` | ADR-0004 (:68-72): the provider opens a WebSocket to `media-relay` | B2 as written; amend ADR-0004 |
| Where VAD runs | ADR-0005 (:79-80): `media-relay` | The built voice pipeline: in-process audio intelligence | The orchestrator (amend ADR-0005) |
| AI tier | `c4-container.md:115-120`: Python `asr-gateway`, `ai-orchestrator`, `tts-gateway` over the network | The built Go `voice` pipeline with provider ports | In-process; gateways remain possible as providers |
| Live state | `c4-container.md:52,92`: Redis | `voicesession`: in memory, per call (owner-approved privacy property) | In memory only |
| Who hosts calls | ADR-0017 §8: `services/go/voice` "will not process audio" | — | `session-orchestrator` (no conflict with ADR-0017) |

## 4. Implementation dependencies (all blocked until the decisions above)

1. The review (§1) and acceptance (§2) of ADR-0041.
2. The amendment records for C4, ADR-0004 and ADR-0005.
3. `session-orchestrator`:
   - Go 1.23 → 1.25;
   - a `Runner` hosting one `voicesession.Session` per call;
   - the ≥ 90% critical-module coverage gate (`voicesession` is at 91.3%; the service code would be new).
4. The call-control contract in `contracts/proto`, with generated code (`docs/voice/CALL-CONTROL-CONTRACT.md` §4 is the draft).
5. Session-aware routing from `media-relay` to the pod that holds the call.
6. External, separately approved:
   - a carrier and CPaaS;
   - staging P1-38 (NO-GO);
   - X4 for transfer;
   - mTLS and workload identity on the call-control stream (no service mesh has been chosen);
   - real providers (OD-17, OD-5, the LLM category).

## 5. Human review handoff (VA-8)

The packet for the independent reviewer is [`docs/adr/reviews/0041-human-review-handoff.md`](../adr/reviews/0041-human-review-handoff.md). It covers:
- what to review, and at which commit;
- the pre-reading;
- the questions for each of R1–R4;
- cross-cutting checks: privacy, residency and reversibility;
- the verdict record.

It answers none of the questions on the reviewer's behalf. Giving a reviewer access to the unpushed branch needs the owner's approval.

## 6. Owner decision record (to complete after the review)

Each choice and what follows from it:

| # | Choice | What follows |
|---|---|---|
| **O1** | Accept ADR-0041, accept with conditions, or reject. Each of R1–R4 may be decided separately | **Accept:** the ADR becomes Accepted, and amendment records for C4, ADR-0004 and ADR-0005 are written. **Conditions:** recorded in the ADR before acceptance. **Reject R*n*:** that part is redrafted, and nothing is built on it |
| **O2a** | Authorise the `session-orchestrator` Go 1.23 → 1.25 upgrade and a `Runner` hosting one session per call | A service change under the ≥ 90% coverage gate; local only until deployment is separately approved |
| **O2b** | Authorise the call-control contract in `contracts/proto`, with generated code | A contract change; consumers (`media-relay`) are unaffected until wired |
| **O2c** | Authorise the amendment records (C4, ADR-0004, ADR-0005) | Documentation only; follows O1 |
| **O3** | Accept, for screening calls, that a crashed process ends its calls | Revisit when a pod failure must be survived mid-call, or when restarts drop more than 5% of calls over 7 days |

```
Owner:                 Date:            ADR commit:
Review record:         docs/adr/reviews/0041-review-<date>.md
O1:  R1 ___  R2 ___  R3 ___  R4 ___      (accept / conditions / reject)
     Conditions:
O2:  a ___   b ___   c ___               (authorise / not now)
O3:  ___                                 (accept / reject)
```

Until this record is complete, ADR-0041 stays Proposed, and nothing is hosted, wired or deployed on the strength of it.
