# Text-size policy: one unit for every bound (VA-8 §3)

- **Status:** **D5–D7 APPROVED and IMPLEMENTED** (VA-9, 2026-11-27). Every text limit now counts Unicode code points, and the approved numbers are unchanged; see §7. §1–§3 describe the state before VA-9 and the comparison that led to the decision.
- **Was:** RECOMMENDATION for owner confirmation, 2026-11-27.
  - **Changed now (a defect fix, no change of meaning):** every cut is made at a boundary that splits no user-perceived character (`voice.ClipText`).
  - **Not changed:** the counting unit (bytes), the configuration fields, their defaults and what they mean. Changing the unit changes the meaning of owner-approved limits, so it waits for D5–D7 (§6).

## 1. The limits that exist today

| Limit | Where | Value | Unit | At the limit | Used by |
|---|---|---|---|---|---|
| `voice.Config.MaxTranscriptChars` | `voice/config.go` | default 4,096 | not stated (validated only as positive) | documented as **refused** | **Nothing**: no code reads it; no file or environment loader exists |
| `voice.Config.MaxResponseChars` | same | default 8,192 | not stated | not stated | Nothing |
| `PipelineConfig.MaxTranscriptChars` | `voice/pipeline.go` | 0 (off) unless set | **bytes** | **cut**; recorded as `TranscriptCut` | The pipeline (VA-7) |
| `PipelineConfig.MaxResponseChars` | same | 0 (off) unless set | **bytes** | **cut** at the last whole sentence; turn `response_too_long` | The pipeline (VA-7) |
| `WindowLimits.MaxCharsPerSide` | `voicesession/window.go` | 1,000 (owner-approved) | **bytes** | **cut** when kept as context | The session; also passed down as the pipeline's two bounds |
| `WindowLimits.MaxChars` | same | 4,000 (owner-approved) | **bytes** | oldest exchanges dropped | The session |

**Findings:**
1. **The approved wording and the implementation differ.** The owner approved "1,000 characters per side" and "4,000 total characters"; the code counts **bytes**. For English they are the same. For Hindi they are not (§2).
2. **Two `MaxTranscriptChars` with different meanings.** The provider configuration's field says it *refuses*, has no unit and is not wired; the pipeline's field *cuts* and counts bytes. Nothing uses the first, so nothing is inconsistent at run time yet — but a service built from `voice.Config` would get a different behaviour from the same name.
3. **Fixed now: cuts split characters.** Both cuts (the pipeline's and the window's) backed off only to a code-point boundary. A Devanagari conjunct such as स्ते is several code points, so a cut could leave a half-consonant (नमस्), strip a vowel sign (कि → क) or leave a dangling joiner — a different word for the engine and the model. Cuts now keep every character whole, by Unicode's cluster rules (a virama joins only a following consonant of its own script, so "जगत्" and Tamil "நான்" end where they end).
4. **One limit of the answer's cut.** The answer is bounded a token at a time, so a cut cannot see a character the model's tokeniser split across two tokens (a consonant in one, its vowel sign in the next). This is mostly hidden: at the bound only completed sentences are spoken and the tail is dropped. It can show only in the fallback that speaks a cut tail when no sentence was complete. The transcript and the window are cut as whole strings, without this limit.

## 2. What 1,000 "characters" holds, measured

Measured on one placeholder sentence per language ("I would like to check my balance please" and its equivalents): bytes, Unicode code points, and user-perceived characters counted by the same rules as `ClipText`. Ratios vary with the text; these are representative, not exact.

| Text | Bytes per visible character | Code points per visible character | 1,000 **bytes** holds about | 1,000 **code points** holds about |
|---|---|---|---|---|
| English | 1.0 | 1.0 | 1,000 characters | 1,000 characters |
| Hindi (Devanagari) | 4.4 | 1.6 | **230** characters | 610 characters |
| Bengali | 4.5 | 1.7 | 225 characters | 600 characters |
| Tamil | 5.6 | 2.0 | 180 characters | 500 characters |
| Mixed Hindi and English | 1.7 | 1.1 | 590 characters | 900 characters |

Under today's byte unit a Hindi caller gets **about a quarter** of the room an English caller gets, in the transcript, the answer and the context window alike.

## 3. The three units compared

| | Bytes (today) | Unicode code points | User-perceived characters (grapheme clusters) |
|---|---|---|---|
| **Fair across scripts** | No: Hindi ≈ ¼ of English | Closer: Hindi ≈ 60% of English per visible character | Yes, by definition |
| **Matches "characters" as approved** | Only for English | Approximately | Exactly |
| **Memory bound** | Exact | ≤ 4 bytes each, so 1,000 → at most 4,000 bytes | Unbounded per character in theory (one character can carry many marks); needs a byte ceiling as well |
| **Model cost** | Tracks tokens loosely (Indic text costs more tokens per character in most tokenisers, as it costs more bytes) | Lets Indic text cost about 2–3× today's tokens at the same number | As code points, or more |
| **Cost to compute** | Free (`len`) | Cheap (`utf8.RuneCountInString`) | Needs Unicode segmentation (UAX #29 with the Unicode 15.1 Indic conjunct rule): a new dependency or a maintained implementation |
| **Deterministic across versions** | Yes | Yes | Changes with Unicode versions |
| **Where it can cut** | Anywhere, so must back off | Anywhere, so must back off | On a boundary by construction |

Whatever the unit, the **cut** must keep characters whole; that is now done for all of them.

## 4. Recommendation

**One policy for every text bound in the voice path:**

1. **Unit: Unicode code points**, named `...Chars` as today. It is the closest cheap, deterministic measure to the approved wording, and it is far fairer to Hindi and the other Indic languages than bytes (≈ 60% of English per visible character instead of ≈ 25%).
2. **Cut on a whole user-perceived character** (done now), never refuse: refusing a long transcript loses the caller's whole turn, and refusing an answer leaves silence.
3. **A byte ceiling stays implicit:** at most 4 bytes per code point, so the 4,000 total is at most 16,000 bytes of memory per call — still small, in memory only, never stored.
4. **One source of each value:** the session's `WindowLimits` (6 / 4,000 / 1,000, owner-approved) remain the source; the session passes the per-side value to the pipeline as today. `voice.Config.MaxTranscriptChars` and `MaxResponseChars` are re-documented as the outer **ceiling** a service may apply when it builds pipelines from configuration (the smaller of the two applies), with the same unit and the same cut — not refuse.

**Why not grapheme clusters:** they match "characters" best, but need a segmentation dependency (supply-chain review) or a hand-maintained UAX #29, change with Unicode versions, and still need a byte ceiling. `ClipText` already uses the cluster rules where they matter most — at the cut.

**What the change would do to the approved limits:** for English, nothing. For Hindi, the transcript, answer and window could hold about 2.6× today's text, and the model's context about 2–3× today's tokens. That is a cost and latency change the owner should accept explicitly.

## 5. Tests (VA-8, all passing)

- `voice/textbound_test.go`:
  - English, Hindi, Bengali, Tamil, mixed, both joiners and emoji modifiers; never inside a conjunct, never before a vowel sign, never after a ZWJ, a non-joiner ends its cluster, and a word ending in a virama (Hindi जगत्, Tamil நான்) is kept whole;
  - an answer ending exactly at the bound in such a word, followed only by a space, is not cut;
  - the same properties at **every** bound for six sentences (English, Hindi, mixed with a joiner, Bengali, Tamil, emoji with Hindi): a prefix, within the bound, valid UTF-8, a whole-character cut;
  - a Hindi transcript over its bound reaches the engine cut on a whole character with its joiners kept;
  - a Hindi answer over its bound ends on the danda of its last whole sentence;
  - a mixed English and Hindi answer within its bound is spoken whole.
- `voicesession/window_test.go`: the window keeps a Hindi side whole or cuts it on a whole character.
- Mutation check: with the whole-character back-off removed, 19 assertions fail.

## 6. Owner decisions (approved 2026-11-27)

| # | Decision | Recommendation |
|---|---|---|
| **D5** | The unit of every `...Chars` limit | **Unicode code points**, keeping the approved numbers (6 / 4,000 / 1,000) |
| **D6** | `voice.Config.MaxTranscriptChars` / `MaxResponseChars` | Keep as the outer ceiling for a service built from configuration: same unit, **cut not refuse**, the smaller bound applies. Rename only if the owner prefers (it is exported API) |
| **D7** | Accept the cost change for Indic languages under D5 | Accept: about 2–3× today's model tokens for Hindi context at the same limits, still bounded per call and in memory only |

After D5–D7, the change is one commit: `ClipText` gains a code-point bound, the three places that count (`boundTranscript`, `admit`, the window) switch to it, tests are updated, and `PROVIDER-CONTRACTS.md` is corrected.

## 7. As implemented (VA-9)

- **D5, code points everywhere:**
  - `voice.ClipText(s, maxChars)` counts code points and still cuts only on a whole user-perceived character;
  - the transcript bound (`boundTranscript`) and the answer bound (`admit`) count code points;
  - the session's context window counts code points: each side, and the total.
  - The approved numbers are unchanged: 6 exchanges, 4,000 in all, 1,000 per side. A byte count is no longer a user-facing limit anywhere.
- **D6, `voice.Config` as the outer ceiling.** `Config.ApplyTextCeiling(pc)` lowers a pipeline's `MaxTranscriptChars` and `MaxResponseChars` to the configuration's, and fills them if the pipeline leaves them unbounded. Text over a limit is cut, never refused.
  - **Where it applies:** nothing builds a pipeline from `voice.Config` yet, because there is no service. The session takes a `PipelineConfig` directly, with its own 1,000 per side, which is already below the 4,096 and 8,192 ceilings.
  - The service that builds pipelines from `voice.Config` must call `ApplyTextCeiling`. That is recorded here and in `PROVIDER-CONTRACTS.md` as a wiring requirement for the service (VA-9 review M2), not as something already active. Configuration compatibility is preserved: same fields, same defaults (4,096 and 8,192), same validation (positive). Only the documented meaning changed, from "refused" to "an outer ceiling, cut".
- **D7.** The cost is accepted; nothing was activated. No model runs, and paid inference stays unauthorised.
- **Tests:**
  - `voice/textbound_test.go`: every earlier case restated in code points, with properties checked at every bound.
  - `TestSafety_AHindiTranscriptWithinItsCharacterLimitIsWhole`: about 700 code points (over 1,000 bytes) reach the engine whole.
  - `TestConfig_TheTextLimitsAreAnOuterCeiling`.
  - `voicesession/text_e2e_test.go`: Hindi within 1,000 characters and over 1,000 bytes is whole end to end. Hindi over 1,000 characters is cut to at most 1,000 on a whole character. English and mixed text are whole. The model and the window always hold the same prefix of what was said, with nothing added.
