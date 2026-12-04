# ADR-0041: owner decisions O1–O3 (decision record, not yet decided)

- **ADR:** [0041](../adr/0041-voice-session-orchestrator-hosting.md), **Proposed**. This record does not accept it, and every decision below is blank.
- **Order:**
  1. The independent human review of R1–R4 comes first ([handoff](../adr/reviews/0041-human-review-handoff.md)). It needs the owner's separate approval for reviewer access.
  2. The owner then decides O1–O3 here.
  3. The completed fields are copied into the ADR's Approval record section.
- **Not part of this:** OD-12, the human security review. It stays mandatory after product integration and before production or Play Store publication.

## Choices

The recommendation column is AI-prepared advice, not a decision.

| # | Decision | Options | AI-prepared recommendation | Context |
|---|---|---|---|---|
| **O1** | Accept ADR-0041 | Accept / accept with conditions / reject, for each of R1–R4 separately; and the scope of frozen records it changes (handoff §4) | Decide only after the review, taking the reviewer's conditions and the freeze questions (handoff §3) into account | The host-agnostic pieces are built, so acceptance unblocks only the host itself (`SESSION-SERVICE-DESIGN.md` §9) |
| **O2a** | The `session-orchestrator` host | Authorise the Go 1.23 → 1.25 upgrade and the `callhost` runner / not now | Only after O1 | The runner is specified (`SESSION-SERVICE-DESIGN.md` §2): it is the `Manager` plus a call source |
| **O2b** | The call-control contract | Authorise `contracts/proto` with generated code / not now | Only after O1 | `CallSource` is the seam it fills |
| **O2c** | The records of the change to frozen ADRs and C4 | Form: partial supersession (precedent: ADR-0010 §5(a) by ADR-0035) or another form the owner rules permissible. Timing: in the acceptance pull request (rule 4) or a follow-up | With O1; the form is the owner's reading of `ARCHITECTURE_FREEZE.md` §6 | Rule 1: never edit an accepted ADR. Rule 4: diagrams in the same pull request |
| **O3** | Calls in a failed or restarting process end | Accept for screening / require survival. Shutdown drain: (a) accept cancellation at the deadline; (b) lengthen `ShutdownTimeout` and the pod's termination grace, above 30 s; (c) a goodbye before cancelling, once wording is approved | `SESSION-SERVICE-DESIGN.md` §5 suggests (a) now and (b) once call-length data exists, with `ShutdownTimeout` always above the 30 s session drain | `ShutdownTimeout` is 25 s (`platform/config.go:341`); the session drain is bounded at 30 s (`voicesession/session.go:44`); `deployment.md:121` and ADR-0041 §9 require a grace longer than the longest call; I6 may be narrowed (handoff §7) |

## Decision and approval record (complete after the review; every field blank)

The fields match `docs/adr/README.md`, "The approval record", and the ADR template's Approval record.

```
ADR-0041 — owner decision and approval record
Status until every required field is complete: PROPOSED

Version
  Reviewed commit SHA (full):           ________________________________________
  ADR file SHA-256 at that commit:      ________________________________________

Independent human review
  Reference (review file or PR #327 review link): ______________________________
  Reviewer, GitHub account, independence statement: ____________________________
  Date / verdict per R1–R4 / conditions: _______________________________________

Classification (owner's final)
  High-risk: yes / no      Rationale: __________________________________________

Freeze review trigger (ARCHITECTURE_FREEZE.md §6, rule 2)
  Frozen ADR and trigger that fired, with observable evidence, or the owner's recorded
  ruling if none fired: ADR-0002 ____  ADR-0004 ____  ADR-0005 ____
                        ADR-0006 ____  ADR-0007 ____  ADR-0011 ____

Owner decision            Date: ________  How given: ________  Pull request: ________
  O1   R1 ____  R2 ____  R3 ____  R4 ____         (accept / conditions / reject)
       Conditions: ______________________________________________________________
       Frozen records in scope: ADR-0002 __ 0004 __ 0005 __ 0006 __ 0007 __ 0011 __ C4 __
  O2a  ____   O2b  ____                           (authorise / not now)
  O2c  ____   Form: ________________   Timing: same PR / follow-up
  O3   ____                                       (accept / require survival)
       Shutdown drain: (a) accept cancellation / (b) lengthen to ____ s / (c) goodbye first

Invariant sign-offs (rule 5; per invariant: current wording, new wording, signer, date)
  I6 (drain before terminating):     narrowed? yes / no   ______________________________
  I9 (no audio written to disk):     extended to session-orchestrator? yes / no   ________
  Others (I2, I10): __________________________________________________________________

Other approvals (where required: who, when, link)
  Privacy and legal (ADR-0012 retention and residency): ______________________________
  Security / SRE (internal relay authentication, shutdown behaviour): _________________

AI involvement
  ADR-0041, its review handoff, decision summary and this record were drafted and
  corrected by Claude Code (AI-prepared). AI-performed reviews: ______________________
  No AI review counts as the independent human review.

Does not authorise
  Deployment; real providers; telephony or carrier integration; staging; OD-12 closure;
  any change to a frozen module. Further: ______________________________________________

Supersedes
  ______________________________________ (ADR and section, or "nothing"; each superseded
  ADR then gets a "Superseded by ADR-0041" note in the index)
```
