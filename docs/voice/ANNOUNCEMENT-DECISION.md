# The caller announcement: facts, truthful statements and open questions

- **Status:** DECISION DOCUMENT for the owner, 2026-11-21. **Not legal advice.** Nothing here is a legal conclusion, and nothing here is approved.
  - The questions in §6 are for qualified counsel. The repository records that "No counsel is engaged" (`docs/translation/QUESTIONS.md:135`).
  - It also records that the announcement catalogue "needs legal review per locale before any call is screened" (`DOMAIN_FREEZE.md:258`).
- **Why it matters:**
  - The announcement is the caller's lawful basis (I1; ADR-0012 §5.1).
  - The orchestrator (VA-5b) will not screen a call without an approved announcement, so this decision gates every real call.
  - It is also the only statement every caller hears, so it must be true.
- **Evidence:** a read-only survey of the code and documents at `0a513fe`, 2026-11-21. Citations are inline.

## 1. What the code does with a caller's audio today

**In one sentence:** no code today records a call. Nothing stores caller audio or a transcript, and nothing captures audio from a real call.

| Question | Finding | Evidence |
|---|---|---|
| **Is any real call's audio captured?** | **No.** No service builds a voice pipeline, no carrier adapter exists, and the Android app has no microphone permission | `services/go/voice/cmd/server/main.go:11-14`; `telephony-gateway/main.go:95-102`; `android/app/release-permissions.txt` (no `RECORD_AUDIO`); no `MediaRecorder` or `AudioRecord` anywhere |
| **Is caller audio stored?** | **No** durable store of call audio exists | No `RecordingArtefact` in code (it exists only in `docs/domain/13-voice.md`); `media/recovery.go:20-24` "A store holding audio is a recording system… The default is off"; the only stream store is in memory |
| **Does audio touch disk at all?** | **Only in one development adapter, transiently.** `whispercli` writes each utterance to a temporary WAV file (mode 0600), with the tool's text output beside it, and deletes the folder when the stream closes. If a stream is never closed, the folder remains (SEC-2, accepted as low) | `voice/providers/whispercli/whispercli.go:277-283, 483-484, 713-716, 720-768`; `docs/voice/SECURITY_AUDIT.md:87-103`. It is "a development convenience, not a real-time recogniser" (:26-28). `whispercpp` uses stdin and stdout and writes no files; `piper` uses raw output, no files |
| **Is audio processed?** | **Yes, by design, when calls exist:** transiently, in memory, to recognise speech (STT), detect speech and barge-ins, and synthesise replies | The voice pipeline (`packages/go/voice`) |
| **Is a transcript or derived data kept?** | **No.** No transcript table exists. Events carry no content. The orchestrator's context is in memory and cleared at the end of the call | `persistence/schema.sql` never applied (ADR-0015:146-149); `voice/events.go:87-91`; `voicesession/ports.go:22-24`, `actor.go` `finish` |
| **Does audio leave India?** | **Not today:** no provider runs. The one cloud recogniser adapter pins `asia-south1` and is unused | `speechproviders/google/google.go:10-13` |

## 2. What the policy says the announcement must say

- **ADR-0012 §5.1** (Accepted; "Consulted: Legal, Security"): the announcement must identify the agent "as an AI, stating that the call is being screened on the subscriber's behalf, and stating that it is being recorded". It is model-free.
- **ADR-0012 §5.1, the lawful basis:**
  - "Continuing the call is the caller's affirmative action."
  - A caller who hangs up during the announcement leaves no durable record "within the ephemeral window". That window's length is never defined; `EPHEMERAL` means "Duration of the call" (`01-modelling-conventions.md:79`).
- **ADR-0012 §5.2:**
  - "Audio recording is off by default."
  - It requires the subscriber's opt-in and the caller having heard the announcement.
  - Persistence is a policy-gated action by `transcript-service` (which does not exist yet).
- **I1:** a "deterministic, model-free announcement identifying the AI and the recording".
- **Domain 14:** a versioned, per-locale, immutable `Announcement` value with `LEGAL_HOLD`. Each play is evidenced by `announcement_played.v1`.
- **Glossary:** it "is not a greeting and it is not configurable".

## 3. The conflict

- The policy requires the sentence "it is being recorded".
- Today nothing records, and once calls exist the default is still **no** audio recording (ADR-0012 §5.2).
- So, under the current default, "This call is being recorded" would very likely be untrue for most callers.
- The owner's instruction for this milestone is explicit: do not claim a call is recorded unless recording is implemented and the legal requirements are verified.
- The conflict is already recorded as an open legal question (`G4-G5-CALLER-WORDING-PROPOSAL.md` §2). Nobody has answered it.

**Statements that are true today, and would remain true once the voice path is wired (with no recording):**

| Statement | True? |
|---|---|
| The caller is speaking with an automated AI assistant | Yes |
| The assistant is screening the call for the person called | Yes (the product's purpose) |
| What the caller says is processed automatically (transcribed in real time) | Yes, once calls run |
| **The call is recorded** | **No.** Nothing records, and the designed default is off |
| The call is not stored | **Not safe as an absolute.** Call metadata will exist; the development recogniser writes temporary files; transcript retention is opt-in by design. Do not say it |
| The person called will receive a summary or transcript | **No.** Post-call reports (A27) do not exist |

## 4. Candidate announcements (English; none approved)

| ID | Wording | True today? | Fits ADR-0012 §5.1 as written? | Note |
|---|---|---|---|---|
| **ANN-P** (recommended for review) | "Hello. You've reached an AI assistant that is screening this call for the person you called. What you say will be processed automatically." | **Yes** | **No**: it omits "recorded". Requires counsel's view, and then an amendment of ADR-0012 §5.1 and I1 by the owner and architecture | States what actually happens |
| **ANN-PN** | "Hello. This is Lily AI, an automated assistant screening this call for the person you called. What you say will be processed automatically." | Yes | No (as ANN-P) | Names the product; see §5 |
| **ANN-R** | "Hello. You've reached an AI assistant that is screening this call for the person you called. This call is being recorded." | **No**: not true today, and not by default once built | Yes | **Must not be used** until recording is implemented and is actually on for that call |
| **ANN-C** | Per call: ANN-R when the subscriber's audio-retention consent is on, ANN-P otherwise | Only once consent records (OD-4) and recording exist | Partly | Two announcement versions per locale; conflicts with "not configurable"; needs an architecture decision |

**Recommendation:** take ANN-P (or ANN-PN, per §5) to counsel as the candidate, with ANN-C as the long-term shape if recording is ever offered. **Never ANN-R** while recording is not real.

## 5. Naming: with and without "Lily AI"

- **Facts:**
  - The product is Lily AI (owner, 2026-11-05; `M1-APPROVAL-REQUESTS.md:24`).
  - The naming review (F26) is pending, and trademark counsel is a separate owner approval.
  - The design foundations reject anthropomorphic AI, including "human names", because it "undermines the caller announcement" (`docs/design/01-foundations.md`, Principle 2).
  - "Lily" is also a human given name.
  - ADR-0007: the assistant "must identify itself as an AI".
- **Without the name (ANN-P):**
  - Nothing to conflict with, and nothing to change if F26 renames the product.
  - The caller does not learn which service answered.
- **With the name (ANN-PN):**
  - "Lily AI, an automated assistant" names a product, not a persona, and says "automated" and "AI" in the same breath, which limits the anthropomorphism risk.
  - It still says a human given name to a caller who may not know the product. F26 and trademark counsel may change it.
  - Any change after launch means a new announcement version.
- **Recommendation:**
  - ANN-P (no name) until F26 and trademark counsel conclude.
  - If the name is approved, use the product form ("This is Lily AI, an automated assistant"), never a persona form ("I'm Lily").
  - **The naming decision is yours; this does not make it.**

## 6. Questions for qualified legal review (checklist)

Each needs counsel's answer. None is answered here.

1. **Notice and lawful basis.** Under the DPDP Act 2023, is an announcement followed by the caller continuing a sufficient basis for processing a caller's voice and words, as ADR-0012 §5.1 assumes? Does the caller count as a data principal whose notice must meet the Act's notice requirements?
2. **The recording statement.** Is "this call is being recorded" required when audio is processed in real time but not retained? Is it permitted when untrue? Is ANN-P's "processed automatically" sufficient notice? (This decides whether ADR-0012 §5.1 and I1 must change.)
3. **Transient storage.** Does a temporary file written during recognition and deleted afterwards (the development adapter) count as recording or storage? Recommendation regardless: that adapter is never used in production.
4. **A variable announcement.** May the announcement differ per call, according to the subscriber's retention settings (ANN-C)? How does that square with an announcement that is "not configurable"?
5. **Interception and third-party calls.** Do Indian telecom or IT laws treat an AI answering and processing calls made to a subscriber as interception or recording requiring more than notice? Does the subscriber's consent cover the caller?
6. **TRAI TCCCPR 2018.** Does it apply to inbound calls answered by an automated assistant (ADR-0012 cites it)?
7. **Language.** Must the notice be in the caller's language, or the subscriber's? Six languages are planned; is English acceptable until the others are reviewed?
8. **Cross-border processing.** If a model or speech provider outside India is ever used (ADR-0012 §5.4, opt-in), must the caller be told?
9. **Derived data shared with the subscriber.** If post-call reports (A27) are built, must the announcement say the person called will receive a summary or transcript?
10. **The ephemeral window and metadata.** How long may a caller's number and call metadata be kept when they hang up during the announcement (the window is undefined)?
11. **Children and vulnerable callers.** Is any additional notice or handling required?
12. **Governance prerequisites.** The repository lists the DPIA, a Grievance Officer, the data map and the erasure runbook as launch blockers (ADR-0012:334-336), and a DPO if designated a Significant Data Fiduciary (:342). `docs/compliance/`, which ADR-0012 cites, does not exist.

## 7. Decisions requested from the owner

1. Engage qualified legal review on §6, at least questions 1, 2, 4, 5 and 7, before any announcement is approved.
2. Confirm that the announcement will not say "recorded" while nothing records (ANN-R is barred).
3. Take ANN-P (or ANN-PN) to counsel as the candidate.
4. The naming choice for the announcement (§5), after F26.
5. If counsel agrees with a processing statement: amend ADR-0012 §5.1 and I1 by a new ADR (ADRs are immutable once accepted).
