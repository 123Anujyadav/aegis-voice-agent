# ADR-0041: decision summary

- **Status:** [ADR-0041](../adr/0041-voice-session-orchestrator-hosting.md) is **Proposed** and stays Proposed. Nothing is implemented, placed or deployed on the strength of it. No accepted ADR is amended and no trust boundary is changed (owner, 2026-11-21, VA-7 §5).
- **Classification (proposed; the owner's is final):** high-risk under `docs/adr/README.md`, because it would change accepted, **frozen** ADRs (ADR-0001 to 0012 are frozen) and change where audio and call state live. It therefore needs **both** an independent human review and the owner's acceptance.
- **Freeze governance:** `ARCHITECTURE_FREEZE.md` §6 applies:
  - rule 1: supersede, never edit;
  - rule 2: a review trigger must have fired;
  - rule 4: diagrams change in the same pull request;
  - rule 5: owner sign-off for a narrowed invariant.

  Nothing here assumes an amendment is permitted. The handoff §3 sets out each rule against ADR-0041.

## 1. Decisions needing an independent human review

The reviewer must be a person who is neither the owner nor the drafter, reviewing an exact commit.

| # | Decision (ADR-0041 §5) | Why it needs review |
|---|---|---|
| R1 | Run the AI pipeline (recognition, generation, synthesis through provider ports) **in-process** in `session-orchestrator`, not as Python AI-tier gateways | Would change the C4 container view and the placements in ADR-0002, ADR-0005 (`asr-gateway`), ADR-0006 (`ai-orchestrator`), ADR-0007 (`tts-gateway`) and ADR-0011's hop owners (handoff §4) |
| R2 | **Speech detection and barge-in run in the orchestrator**, beside the output writer; `media-relay` does no VAD | Would change ADR-0005's placement of VAD (:79-80) and the owner of ADR-0011 hop 1 |
| R3 | **Live call state in process memory only, never Redis**; a crashed process ends its calls (no cross-process failover) | Changes where call state lives; a deliberate availability trade-off for privacy; touches invariant I6 (handoff §7) |
| R4 | Carrier media **keeps entering at `telephony-gateway`** (trust boundary B2 unchanged) and is relayed to `media-relay`; ADR-0004's "WebSocket to `media-relay`" (:66-69) is the text that would change | Would change ADR-0004, though it deliberately does not move a trust boundary; the internal hop has no ADR-0011 allocation and no chosen authentication |

## 2. Decisions needing the owner's acceptance

The owner accepts only after the review in §1:

- **O1:** accept ADR-0041 as a whole, or with conditions (any of R1–R4 may be rejected separately).
- **O2:** authorise the follow-on work, each item separately:
  - the service's Go 1.25 upgrade and a `Runner`;
  - the call-control contract moving into `contracts/proto` with code generation;
  - the records of the change to C4 and to each frozen ADR in the scope O1 settles, in the form `ARCHITECTURE_FREEZE.md` §6 requires (partial supersession or otherwise, the owner's decision; diagrams in the same pull request).
- **O3:** accept the failover trade-off in R3 for screening calls, including what a restart does to live calls (the 25 s `ShutdownTimeout` against the 30 s session drain, and `deployment.md:121`'s termination grace). The trigger to revisit is a requirement to survive a pod failure mid-call, or more than 5% of calls dropped by restarts.

## 3. Conflicting architecture documents (as they stand)

| Topic | Says one thing | Says another | ADR-0041 proposes |
|---|---|---|---|
| Where carrier media lands | `c4-container.md:129-130` and `trust-boundaries.md:74` (B2): CPaaS media into `telephony-gateway` | ADR-0004 (:66-69): the provider opens a WebSocket to `media-relay` | B2 as written; change ADR-0004 (form per freeze §6) |
| Where VAD runs | ADR-0005 (:79-80): `media-relay` | The built voice pipeline: in-process audio intelligence | The orchestrator (change ADR-0005) |
| AI tier | `c4-container.md:35-37`, :62-72, :147-149: Python `asr-gateway`, `ai-orchestrator`, `tts-gateway` over the network (rationale :116-120); ADR-0005 (:14, :76-77), ADR-0006 (:14, :322), ADR-0007 (:14, :67-68) | The built Go `voice` pipeline with provider ports | In-process; gateways remain possible as providers |
| Hop owners | ADR-0011 (:90-102): hops 1, 4–8 owned by `media-relay`, `asr-gateway`, `ai-orchestrator`, `tts-gateway` | The built pipeline runs them in one process | `session-orchestrator`, or providers behind its ports; the internal relay hop has no allocation |
| Live state | `c4-container.md:52,92`: Redis | `voicesession`: in memory, per call (owner-approved privacy property) | In memory only |
| Shutdown with live calls | `deployment.md:121` and ADR-0041 §9: termination grace longer than the longest screening session; I6 (drain before terminating) | Platform `ShutdownTimeout` 25 s; session drain bounded at 30 s (`SESSION-SERVICE-DESIGN.md` §5) | Open: O3 |
| Who hosts calls | ADR-0017 §8: `services/go/voice` "will not process audio" | — | `session-orchestrator` (no conflict with ADR-0017) |

## 4. Implementation dependencies (all blocked until the decisions above)

1. The review (§1) and acceptance (§2) of ADR-0041.
2. The records of the change to C4 and the frozen ADRs in scope, in the form `ARCHITECTURE_FREEZE.md` §6 requires.
3. `session-orchestrator`:
   - Go 1.23 → 1.25;
   - a `Runner` hosting one `voicesession.Session` per call;
   - the ≥ 90% critical-module coverage gate (`voicesession` is at 92.6% at `40e6919`, locally and in CI; the service code would be new).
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
- the evidence and its limits;
- freeze governance;
- every potentially affected record;
- the pre-reading;
- the questions for each of R1–R4;
- invariants I6, I9 and I2, ADR-0012, relay security, and shutdown;
- the verdict record, as a review file or a GitHub pull-request review.

The drafter's evidence (E1–E4), its three findings and an AI-prepared analysis of R1–R4, the freeze paths and O1–O3 are in [`ADR-0041-TECHNICAL-EVIDENCE.md`](ADR-0041-TECHNICAL-EVIDENCE.md).

It answers none of the questions on the reviewer's behalf. Giving a reviewer access to the branch (pushed 2026-12-04, draft pull request #327) needs the owner's approval.

## 6. Owner decision record (to complete after the review)

Each choice and what follows from it. The owner takes these only after the independent review of R1–R4 is recorded.

| # | Choice | What follows |
|---|---|---|
| **O1** | Accept ADR-0041, accept with conditions, or reject. Each of R1–R4 may be decided separately, and the scope of frozen records it changes is settled here (handoff §4) | **Accept:** the ADR becomes Accepted, with its Approval record complete. The change to C4 and the frozen ADRs in scope is recorded in the form `ARCHITECTURE_FREEZE.md` §6 requires (O2c). **Conditions:** recorded in the ADR before acceptance. **Reject R*n*:** that part is redrafted, and nothing is built on it |
| **O2a** | Authorise the `session-orchestrator` Go 1.23 → 1.25 upgrade and a `Runner` hosting one session per call | A service change under the ≥ 90% coverage gate; local only until deployment is separately approved |
| **O2b** | Authorise the call-control contract in `contracts/proto`, with generated code | A contract change; consumers (`media-relay`) are unaffected until wired |
| **O2c** | Authorise the records of the change to C4 and the frozen ADRs in scope, and decide their form (partial supersession or otherwise) and timing (rule 4: diagrams in the same pull request) | Documentation only; follows O1 |
| **O3** | Accept, for screening calls, that a crashed or restarting process ends its calls, and decide the shutdown drain (25 s `ShutdownTimeout`, 30 s session drain, `deployment.md:121` grace) | Revisit when a pod failure must be survived mid-call, or when restarts drop more than 5% of calls over 7 days. If it narrows I6, the owner's sign-off is recorded (rule 5) |

**The form to complete** is the single canonical record, [`ADR-0041-O1-O3-DECISION-RECORD.md`](ADR-0041-O1-O3-DECISION-RECORD.md). It includes every field the ADR's Approval record requires:
- reviewed commit and ADR file SHA-256;
- independent review reference;
- classification;
- freeze review trigger;
- invariant sign-offs;
- other approvals;
- AI involvement;
- what the decision does not authorise;
- what it supersedes.

Until it is complete, ADR-0041 stays Proposed, and nothing is hosted, wired or deployed on the strength of it.
