# G4 and G5: proposed caller-facing wording

- **Status:** PROPOSAL for owner approval, 2026-11-21. **None of this wording is implemented, wired or spoken anywhere.** No caller-facing behaviour will be built until you approve specific entries by ID.
- **Why a proposal:** G4 (no caller-facing fallback, reprompt or clarification) and G5 (the agent cannot speak first) both need words. The standing rule is "Do not invent caller-facing wording": this document proposes it for decision and does not decide it.
- **Language:** English only. You chose six languages (hi, en, ta, te, ml, kn). Voice-prompt translation is deferred with the speech decisions (OD-17; `docs/phase19/LOCALISATION.md`), and each translation would need native review.
- **Every entry is model-free.** It comes from a fixed, versioned catalogue and is never generated. That is mandatory for the announcement (I1) and proposed for the rest: a fixed sentence cannot be prompt-injected, cannot drift with a model update, and costs no inference.

## 1. Rules the wording must satisfy (from the repository)

| Rule | Source |
|---|---|
| **The announcement:** a deterministic, model-free statement "identifying the AI and the recording". It is the caller's lawful basis. Played at the start of every screening; cannot be skipped or interrupted | I1, `ARCHITECTURE_FREEZE.md`; `conversation/engine.go` INV-CV-2; `docs/domain/12-telephony.md` (`PlayAnnouncement` "Cannot be skipped") |
| It must state: (a) the agent is an AI; (b) the call is screened **on the subscriber's behalf**; (c) the call **is being recorded** | ADR-0012 §5.1 |
| The announcement is a versioned, per-locale, immutable value (`PUBLIC`, `LEGAL_HOLD`). Each play is evidenced by `telephony.call.announcement_played.v1` with its version | `docs/domain/14-ai-orchestration.md` (Announcement) |
| It "is not a greeting and it is not configurable" | `docs/domain/02-ubiquitous-language.md` |
| The assistant must identify itself as an AI. No voice cloning | ADR-0007 |
| **No anthropomorphic AI**: no faces, avatars or human names, because they "undermine the caller announcement" | `docs/design/01-foundations.md` (Principle 2) |
| The product is named **Lily AI** (owner, 2026-11-05). The naming review (F26) is pending | `docs/phase19/M1-APPROVAL-REQUESTS.md`; `docs/PRODUCT-ROADMAP.md` |
| A caller who hangs up during the announcement leaves no durable record | ADR-0012 §5.1 |
| The repair question shapes the engine models: noise → "Could you repeat that"; ambiguous → "A or B?"; low confidence / contradiction → "Did you mean X?"; missing slot → "What date?" | `docs/conversation/CONVERSATION_EVALUATION.md` |

**Existing illustrative strings** (examples in documents, none approved):
- ADR-0006: "Hello, I'm screening this call on behalf of the subscriber — may I ask who's calling and why?"
- `docs/architecture/sequence-diagrams.md`: "I'm an AI screening this call. It is being recorded."
- Android previews (not spoken): "Hello, I am screening this call for the person you called. Please state your name and purpose of calling."

## 2. Decisions needed before any wording can be approved

1. **Naming conflict.** May the announcement say "Lily AI"? The design foundations reject human names for the AI, and "Lily" is one. The options below include one with the name (ANN-B) and one without (ANN-A). Recommendation: ANN-A until F26 closes.
2. **The recording statement.** ADR-0012 §5.1 requires "it is being recorded", while audio retention is opt-in and off by default, and transcript retention is opt-in.
   - Whether the statement is accurate for a subscriber with both off is a legal question.
   - This is statutory and **needs legal review**, not only owner approval. The proposal keeps ADR-0012's requirement verbatim and flags it.
3. **Naming the subscriber.** The caller is untrusted by assumption. The proposal never says the subscriber's name or number: "the person you called".
4. **What happens if the announcement cannot be spoken** (the voice is unavailable)? A live synthesiser is not needed for a fixed sentence. Recommendation: a pre-rendered audio clip per announcement version and locale, played by media directly. If neither is available, the call is not screened. What happens to the call then is a product and telephony decision.

## 3. Proposed catalogue

Each entry has:
- an ID;
- when the orchestrator would use it (VA-5 design §8);
- whether the caller can interrupt it;
- how many times it can play per call.

Placeholders in `{braces}` are filled only from approved label lists, never from caller or model text.

### 3.1 G5: the opening

| ID | Text (English) | When | Interruptible | Per call |
|---|---|---|---|---|
| **ANN-A** (recommended) | "Hello. You've reached an AI assistant that is screening this call for the person you called. This call is being recorded." | First, on every screened call (I1) | **No** | 1 |
| **ANN-B** (if the naming review allows) | "Hello. This is Lily AI, an automated assistant screening this call for the person you called. This call is being recorded." | As ANN-A | **No** | 1 |
| **OPEN-1** | "May I ask who's calling, and why?" | Straight after the announcement; this is the agent's first question | Yes | 1 |

The announcement and the opening question are separate entries on purpose:
- The announcement is legal-hold, versioned notice that should rarely change.
- The question is ordinary product wording that may change.

### 3.2 G4: silence

Owned by the orchestrator's silence policy. This assumes the G6 alternative B (the engine is never told of silence), which is itself **awaiting your confirmation** (freeze analysis).

| ID | Text | When | Interruptible | Per call |
|---|---|---|---|---|
| **SIL-1** | "Sorry, I didn't hear anything. Please go ahead." | No speech for the first silence window | Yes | 1 per silence episode |
| **SIL-2** | "I still can't hear you. If you're there, please say who's calling." | Second consecutive silence window | Yes | 1 per silence episode |
| **SIL-END** | "I'm going to end this call now. Goodbye." | Third consecutive window; then the call ends (`EventTimeout`) | No | 1 |

**Proposed timings, for decision:**
- 6 seconds per window after the agent finishes speaking;
- 3 windows, so about 18 seconds of silence, before the call ends;
- the silence count resets whenever the caller speaks.

### 3.3 G4: clarification (the engine's repair situations)

| ID | Engine diagnosis | Text | Notes |
|---|---|---|---|
| **CL-NOISE** | `Noise`, `Incomplete` | "Sorry, I didn't catch that. Could you say it again?" | Usable without any label list |
| **CL-NOISE-FINAL** | `Noise` when `Clarification.Final` is set | "Sorry, I'm still having trouble hearing you." | Followed by the engine's escalation path (§3.5) |
| **CL-CONFIRM** | `LowConfidence`, `Contradiction` | "Did you mean {intent_label}?" | Needs an approved label per intent |
| **CL-AMBIG** | `Ambiguous` | "Did you mean {intent_label_a}, or {intent_label_b}?" | As above |
| **CL-SLOT** | `MissingSlot` | "Could you tell me the {slot_label}?" | Needs an approved label per slot |

**Recommendation:** approve CL-NOISE and CL-NOISE-FINAL first. The others need a label catalogue that does not exist yet.
- CL-NOISE fits only a `clarify` plan that sets no expectation (noise, incomplete).
- After a `confirm` or `ask` plan, the engine waits for a yes/no or a slot value. Asking the caller merely to "say it again" would leave the engine expecting an answer to a question nobody asked.
- **Owner decision:** until labels exist, should such plans be spoken with CL-NOISE anyway (accepting that mismatch), or left unspoken (G4 remains for them)?

### 3.4 G4: provider failure and apology

| ID | Text | When | Interruptible | Per call |
|---|---|---|---|---|
| **AP-1** | "Sorry, I had a problem there. Could you say that again?" | A planned turn failed or timed out, and the engine recovered (`TurnReport` `failed` / `timeout`) | Yes | up to the fault budget |
| **AP-END** | "Sorry, I'm not able to continue this call right now. Please try again later. Goodbye." | The fault budget is spent (proposed: 2 failed turns in one call) | No | 1 |

A recogniser failure before planning gets no apology: the caller is simply heard on their next attempt, and SIL-1 covers a long gap.

### 3.5 Ending, hand-off and escalation

| ID | Text | When | Status |
|---|---|---|---|
| **END-1** | "Thank you for calling. Goodbye." | The engine plans `end` | Proposed |
| **ESC-1** | "Please hold for a moment." | The engine plans `escalate` | **Not usable yet**: what escalation reaches (the subscriber? a human?) is undefined, and the takeover path is not built |
| **XFER-1** | "Please hold while I connect you." | The engine plans `transfer` | **Not usable**: call forwarding (X4) is not approved |

END-1 deliberately does not say "I'll pass this on": post-call reports (A27) do not exist yet.

## 4. What approval would look like

Approve by ID, for example "approve ANN-A, OPEN-1, SIL-1, SIL-2, SIL-END, CL-NOISE, CL-NOISE-FINAL, AP-1, AP-END, END-1; timings as proposed". Then:
1. The approved English text goes into a versioned prompt catalogue. The announcement is published as an `Announcement` version with `effectiveFrom`, and is legal-hold.
2. The orchestrator (VA-5c) speaks only catalogue entries. An entry that does not exist is silence, never an improvised sentence.
3. Each spoken prompt is recorded by ID and version only, never its text, in the call summary; the announcement also through `announcement_played`.
4. Translations follow the localisation decisions, one locale at a time, with native review.

**Nothing in this document is to be built until then.** The VA-5a tests will use placeholder strings marked test-only, which can never be published.
