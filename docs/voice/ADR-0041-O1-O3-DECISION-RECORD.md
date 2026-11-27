# ADR-0041: owner decisions O1–O3 (decision record, not yet decided)

- **ADR:** [0041](../adr/0041-voice-session-orchestrator-hosting.md), **Proposed**. This record does not accept it.
- **Order:** the independent human review of R1–R4 comes first ([handoff](../adr/reviews/0041-human-review-handoff.md)); that needs the owner's separate approval for reviewer access. The owner then decides O1–O3 here.
- **Not part of this:** OD-12, the human security review, which stays mandatory after product integration and before production or Play Store publication.

| # | Decision | Options | Recommendation | What VA-10 adds |
|---|---|---|---|---|
| **O1** | Accept ADR-0041 | Accept / accept with conditions / reject, for each of R1–R4 separately | Accept after the review, with the reviewer's conditions | The host-agnostic pieces are built, so acceptance unblocks only the host itself (`SESSION-SERVICE-DESIGN.md` §9) |
| **O2a** | The `session-orchestrator` host | Authorise the Go 1.23 → 1.25 upgrade and the `callhost` runner / not now | Authorise after O1 | The runner is specified (§2): it is the `Manager` plus a call source |
| **O2b** | The call-control contract | Authorise `contracts/proto` with generated code / not now | Authorise after O1 | `CallSource` is the seam it fills |
| **O2c** | The amendment records | Authorise records for C4, ADR-0004 and ADR-0005 / not now | Authorise with O1 | — |
| **O3** | Calls in a failed or restarting process end | Accept for screening / require survival | Accept, with the revisit triggers (a requirement to survive a pod failure; more than 5% of calls dropped by restarts over 7 days) | It covers restarts too: at shutdown, calls still live at `ShutdownTimeout` (25 s) are cancelled without a goodbye. Lengthening the timeout and the pod's grace is the mitigation once call-length data exists (`SESSION-SERVICE-DESIGN.md` §5) |

```
Owner:            Date:          ADR commit:          Review record:
O1:  R1 ___  R2 ___  R3 ___  R4 ___     Conditions:
O2:  a ___  b ___  c ___
O3:  ___   Shutdown drain: accept cancellation / lengthen to ___ s
```
