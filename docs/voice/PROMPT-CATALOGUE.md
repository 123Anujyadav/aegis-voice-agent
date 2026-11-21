# Lily AI caller-facing prompt catalogue (for owner review)

- **Status (updated 2026-11-21, VA-6):** **eight entries are APPROVED by the owner and implemented**, as `voicesession.ApprovedCatalogue()` (`catalogue.go`, each pinned verbatim by a test): OPEN-1, SIL-1, SIL-2, SIL-END, CL-NOISE, AP-1, AP-END and END-1, all at version `.v1`.
  - The announcement is **not** approved (ANN-P awaits legal review; ANN-R is barred), so the catalogue holds none and still screens no call.
  - **Nothing is active on a real call:** no telephony, speech or model service is authorised.
  - Everything below not in that list remains a proposal.
- **Original status:** PROPOSAL, 2026-11-21.
  - The orchestrator (`packages/go/voicesession`, VA-5b) speaks only what an approved `PromptLibrary` returns.
  - No such library exists, so today the agent says nothing on its own initiative.
  - With no approved announcement, it does not screen a call at all.
- **Supersedes:** [`G4-G5-CALLER-WORDING-PROPOSAL.md`](G4-G5-CALLER-WORDING-PROPOSAL.md), which this catalogue completes. The rules in that document's §1 still apply.
- **Companion documents:**
  - The announcement's wording and the questions around it: [`ANNOUNCEMENT-DECISION.md`](ANNOUNCEMENT-DECISION.md). **The announcement cannot be approved from this document alone.**
  - The naming question: [`ANNOUNCEMENT-DECISION.md`](ANNOUNCEMENT-DECISION.md) §5.
- **Language:** English only. The other five chosen languages (hi, ta, te, ml, kn) need native review, and they follow the speech decisions (OD-17).
- **Every entry is fixed text:** model-free, versioned, and recorded only by ID and version (I7: identifiers, not content).

## How to read an entry

| Column | Meaning |
|---|---|
| **ID** | Stable identifier; versioned on change (`ANN-A` becomes `ANN-A.v2`) |
| **`PromptKind`** | The orchestrator's slot it fills (`voicesession/ports.go`). "—" means no slot exists yet |
| **Use** | **Mandatory**: the call cannot proceed without it. **Optional**: silence is an acceptable alternative. **Conditional**: only under a stated condition |
| **Trigger** | When the orchestrator would say it, as implemented in VA-5b |
| **Action** | What the orchestrator does around it |
| **Interruptible** | Whether the caller may talk over it |

## 1. Opening

| ID | `PromptKind` | Use | Proposed English wording | Trigger | Action | Interruptible |
|---|---|---|---|---|---|---|
| **ANN-*** | `announcement` | **Mandatory**: no announcement, no screening | See [`ANNOUNCEMENT-DECISION.md`](ANNOUNCEMENT-DECISION.md) §4 for the candidate wordings | The call is answered | Spoken before anything else. On completion, R2 to the engine and a snapshot. If it fails, the call is not screened (`announcement_failed`) | **No** (INV-CV-2, I1) |
| **OPEN-1** | `opening` | Optional | "May I ask who's calling, and why?" | The announcement has completed | The session's own prompt; the engine already listens. If interrupted, no engine event, and the caller's words are the first turn | Yes |

**Dependencies and risks:**
- **ANN:** legal review (the decision document §6); the naming review (F26); a version record (`effectiveFrom`, legal hold).
- **OPEN-1:** "who's calling, and why" is ADR-0006's own example of the opening question. Risk: if it is not approved, a caller may not know they can speak. The announcement alone does not invite them.

## 2. Silence (G6: the session owns silence; the engine is never told)

| ID | `PromptKind` (attempt) | Use | Proposed English wording | Trigger | Action | Interruptible |
|---|---|---|---|---|---|---|
| **SIL-1** | `silence` (1) | Optional | "Sorry, I didn't hear anything. Please go ahead." | The first silence window (proposed 6 s) with the floor the caller's | Spoken; silence is re-armed when it ends | Yes |
| **SIL-2** | `silence` (2) | Optional | "I still can't hear you. If you're there, please say who's calling." | The second consecutive window | As SIL-1 | Yes |
| **SIL-END** | `silence_end` | Optional | "I'm going to end this call now. Goodbye." | The window after the last reprompt | `EventTimeout` (only from an awaiting state), then the call ends (`inactivity`) | No |

**Notes:**
- Defaults are 6 s per window and 2 reprompts (`SilencePolicy`). These are timing decisions for you.
- The count resets whenever the caller speaks.
- Without approved wording, the call still ends after the same windows, in silence.
- **Risk:** a caller on a poor line may be ended. Three windows of 6 s is about 18 s, close to the engine's own 20 s idle setting.

## 3. Clarification (the engine plans these; the session speaks them on its behalf)

| ID | `PromptKind` | Use | Proposed English wording | Trigger | Action | Interruptible |
|---|---|---|---|---|---|---|
| **CL-NOISE** | `clarify_noise` | Conditional: a `clarify` plan that sets no expectation (noise, incomplete) | "Sorry, I didn't catch that. Could you say it again?" | A turn reported `completed (no_response)`, planned `clarify`, no expectation | Spoken as the engine's turn (a barge-in on it is R4); R3 when it ends | Yes |
| **CL-NOISE-FINAL** | — (not yet a slot) | Conditional | "Sorry, I'm still having trouble hearing you." | The engine's final clarification round (`Clarification.Final`) | Would need a slot, or an attempt number on `clarify_noise` | Yes |
| **CL-CONFIRM** | — | Conditional | "Did you mean {intent_label}?" | A `confirm` plan (low confidence, contradiction) | Needs an approved label for every intent. **Today: unspoken (G4); R3 closes the turn** | Yes |
| **CL-AMBIG** | — | Conditional | "Did you mean {intent_label_a}, or {intent_label_b}?" | A `clarify` plan with competing intents | As CL-CONFIRM | Yes |
| **CL-SLOT** | — | Conditional | "Could you tell me the {slot_label}?" | An `ask` plan (missing slot) | Needs an approved label per slot | Yes |

**Risk:** speaking CL-NOISE after a `confirm` or `ask` plan would leave the engine waiting for a yes/no or a value that nobody asked for. VA-5b therefore speaks only CL-NOISE, and only where it fits.

## 4. Provider failure and recovery

| ID | `PromptKind` | Use | Proposed English wording | Trigger | Action | Interruptible |
|---|---|---|---|---|---|---|
| **AP-1** | `apology` | Optional | "Sorry, I had a problem there. Could you say that again?" | A planned turn `failed` (after R7 + `Recover()`) or `timeout` (after R3); or a lost turn (the plan timed out) | Spoken after the engine is back to listening | Yes |
| **AP-END** | `fault_end` | Optional | "Sorry, I'm not able to continue this call right now. Please try again later. Goodbye." | The fault budget is spent: more than 2 turns that failed the caller (a failed planned turn, a timed-out answer, or an utterance whose plan never came; counted together since the VA-6 review) | Spoken, then the call ends (`fault_budget`) | No |

**Notes:**
- A recogniser failure before planning gets no apology: the caller is simply heard on their next attempt.
- When the pipeline stops entirely (`pipeline_stopped`), nothing can be spoken.

## 5. Ending the conversation and the call

| ID | `PromptKind` | Use | Proposed English wording | Trigger | Action | Interruptible |
|---|---|---|---|---|---|---|
| **END-1** | `goodbye` | Optional | "Thank you for calling. Goodbye." | The engine planned `end`, or R3 left it ended | Spoken, then the call ends (`conversation_ended`) | No |
| **END-ESC** | `goodbye` | Conditional | **None proposed** | The engine escalated (clarification budget, policy) | Today the call ends with END-1 if approved. What escalation should reach (the subscriber, voicemail, a human) is undefined | No |
| **TERM-HANGUP** | — | — | **Nothing is said** | The caller hung up | The call ends (`call_ended`) | — |
| **TERM-CANCEL** | — | — | **Nothing is said** | The call is cancelled (supervisor or shutdown) | The call ends (`cancelled`) | — |

**Risk for END-1:** deliberately does not say "I'll pass this on". Post-call reports (A27) do not exist, so it must not promise a message is delivered.

## 6. Future hand-off and transfer (not usable; listed so the gap is visible)

| ID | `PromptKind` | Use | Proposed English wording | Blocked by |
|---|---|---|---|---|
| **XFER-1** | — | Conditional | "Please hold while I connect you." | Call forwarding (X4) not approved; no `Transfer` on `CallLeg`; transfer targets undefined |
| **TAKEOVER-1** | — | Conditional | "Please hold. I'm connecting you to the person you called." | The subscriber takeover feature (domain "Takeover") is not built |
| **ESC-1** | — | Conditional | "Please hold for a moment." | What an escalation reaches is undefined |

**Risk:** promising a connection that then fails is worse than ending the call politely.

## 7. What approval looks like

Approve by ID and version, for example: "approve OPEN-1, SIL-1, SIL-2, SIL-END, CL-NOISE, AP-1, AP-END, END-1, with the timings as proposed". The announcement is approved separately, after legal review (the decision document).

Approved entries become a versioned catalogue that the orchestrator's `PromptLibrary` reads. Anything not approved stays silent.
