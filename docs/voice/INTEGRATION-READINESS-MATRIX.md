# Voice integration readiness matrix (after VA-5b)

- **Status:** 2026-11-21, at `feat/p3-va-callflow-harness`.
- **Scope:** what stands between the locally complete voice path (VA-1 to VA-5b) and a real screened call.
- **Nothing here is activated.** Sources:
  - this branch's code;
  - `docs/phase19/INTEGRATION-READINESS-REQUIREMENTS.md`, `BLOCKER-MAP-2026-11-10.md`, `ROADMAP-INVENTORY.md` and `OD-17-DECISION-BRIEF.md`;
  - the new decision documents in this folder.

| # | Component | Local implementation | External dependencies | Owner decisions | Blockers |
|---|---|---|---|---|---|
| 1 | **Speech recognition (STT)** | Port and router (`speech`, frozen); pipeline integration with confidence (G1), fault reporting (G10), barge-in. Adapters: `whispercpp` (stdin/stdout), `whispercli` (**development only**: temporary files); a Google STT adapter pinned to `asia-south1`, **unused** | A recogniser model and runtime, local or a vendor; for a vendor, a contract and residency | **OD-17** (speech-model access, deferred 2026-11-04); ADR-0005 accepted; cross-border opt-in (ADR-0012 §5.4) if non-India | OD-17; no service builds a pipeline; `whispercli` must never be used in production (temporary audio files) |
| 2 | **LLM inference** | Runtime dispatcher (frozen); `Generator` port; `History` port with the bounded window (VA-5); a local Ollama adapter (**no model pulled**) | A model: a local runtime and weights, or a paid API | The LLM category and **paid inference** (not authorised); ADR-0006 routing (Tier 0 announcement is model-free) | No model; no spending approval |
| 3 | **Text-to-speech (TTS)** | Port and router (frozen); `Speak` (VA-5a) and answer synthesis; a `piper` adapter (raw output, no files); **piper not installed** | A voice model and runtime, or a vendor | **OD-5** (voice selection, depends on OD-17); ADR-0007 (AI self-identification, no cloning) | OD-17 then OD-5 |
| 4 | **Telephony adapter (`CallLeg`)** | The `CallLeg` port (VA-5b) with a test fake; `telephony` package (frozen) with an **unimplemented** `Provider` port; `telephony-gateway` holds only the PostgreSQL fence; `media-relay` is a scaffold | A CPaaS or carrier (SIP / WebSocket media), DID numbers | Carrier and CPaaS choice; where carrier media lands (`c4-container.md` says `telephony-gateway`, ADR-0004 says `media-relay`, which conflict); a call-control contract (none in `contracts/proto`) | **P1-38 staging gate: NO-GO** (A1–A12 unapproved); no carrier adapter |
| 5 | **Call forwarding (X4)** | None. `CallLeg` has no `Transfer`; a `transfer` plan ends the call | DID pool, CPaaS contract, forwarding matrix | **X4** (not approved) | X4; P1-38; OD-4 |
| 6 | **Consent UI and records** | None. Identity has no consent table or API; Android `ConsentVaultScreen` is a debug-only mock-up (toggles default on, "7 days", which contradicts ADR-0012) | — | **OD-4** (consent UI with identity's consent records); ADR-0012 consent table (audio off by default) | OD-4; consent records in identity (ADR-0009) |
| 7 | **Orchestrator hosting** | `voicesession` library (VA-5b), hosted nowhere; `services/go/session-orchestrator` is an empty scaffold (Go 1.23) | Kubernetes `telephony` node group with drain and PDBs (`deployment.md`); mTLS and IRSA | Host choice (recommended: `session-orchestrator`); **a new ADR** on in-process AI, VAD location, no Redis call state, media ingress ([`ORCHESTRATOR-HOSTING.md`](ORCHESTRATOR-HOSTING.md)); CI hardening entry ([`CI-HARDENING-VOICESESSION.md`](CI-HARDENING-VOICESESSION.md)) | The ADR; the 90% critical-module coverage gate (`voicesession` at 81.8%); staging (R2, P1-38) |
| 8 | **Announcement and prompt catalogue** | The orchestrator speaks only approved prompts; **none approved**, so no call is screened | Qualified legal counsel ("No counsel is engaged") | Wording by ID ([`PROMPT-CATALOGUE.md`](PROMPT-CATALOGUE.md)); announcement candidate and legal questions ([`ANNOUNCEMENT-DECISION.md`](ANNOUNCEMENT-DECISION.md)); the recording statement versus ADR-0012 §5.1 and I1; naming (F26, trademark counsel); timings (silence, fault budget) | Legal review per locale (`DOMAIN_FREEZE.md:258`); F26 |
| 9 | **Security and privacy review** | VA-1 to VA-5b independently AI-reviewed; race-tested; no content in logs or events | Independent human reviewer; counsel for privacy | **OD-12** (deferred; mandatory before Play or production); E9 and L1–L6 (DPDP review); ADR-0012 launch blockers (DPIA, Grievance Officer, data map, erasure runbook) | OD-12; E9; `docs/compliance/` does not exist |

## The shortest path to a first real screened call

1. Owner decisions that need no external spend:
   - approve prompts by ID;
   - engage counsel on the announcement;
   - choose the host and authorise the hosting ADR;
   - approve the CI hardening entry.
2. Local work that becomes possible after those:
   - an approved `PromptLibrary`;
   - the hosting ADR;
   - raising `voicesession` coverage to 90%;
   - a `CallLeg` contract (proto) and a local adapter against a fake carrier.
3. External, each needing its own approval:
   - OD-17 then OD-5 (speech);
   - the LLM category (inference);
   - carrier and CPaaS, then P1-38 staging;
   - OD-4 consent records;
   - X4 if transfer is wanted.
4. Before any public caller: OD-12, E9 and L1–L6, and the ADR-0012 launch blockers.
