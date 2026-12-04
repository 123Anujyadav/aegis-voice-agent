# CI: adding `packages/go/voicesession` to hardening's `AI_MODULES`

- **Status:** **DECIDED** (owner, 2026-11-21: "Approve the proposed CI hardening patch"). Applied as one local commit on `feat/p3-va-callflow-harness`. The patch file [`ci-hardening-voicesession.patch`](ci-hardening-voicesession.patch) is kept as the record of exactly what was proposed and approved.
- **Precedent:** Phase 14 T13 (`docs/phase14/FINAL_REPORT.md` §6; ADR-0017 "Consequences"). Adding an entry to `AI_MODULES` is "a new CI decision": assess it, and stop for approval rather than edit CI. This document is that assessment.

## 1. What happened

VA-5b (`451dc2f`) added `packages/go/voicesession` to `go.work` and to `.github/workflows/hardening.yml` `AI_MODULES`. The voice service module then failed:

```
--- FAIL: TestT12_HardeningAllowlistIsIntact
    ci_wiring_test.go:186: AI_MODULES has 18 entries (...), want 17: the 16 recorded at the end of
    Phase 13 T14 plus services/go/voice from Phase 14 T13 — the allowlist changed and the analysis
    needs re-checking
```

`0a513fe` reverted the `AI_MODULES` line and kept the `go.work` entry.

## 2. The guard

`services/go/voice/cmd/server/ci_wiring_test.go`:

| Test | Asserts |
|---|---|
| `TestT12_HardeningAllowlistIsIntact` (line 182) | `len(aiModules) == 17`, and every entry is a module path. Its own comment: it "guards the parse itself, so the two tests above cannot pass vacuously on an empty or truncated list". The exact count is the tripwire that forces any allowlist change to be re-analysed |
| `TestT12_ServiceModuleIsInHardeningAllowlist` | `services/go/voice` is present (the T13 decision) |
| `TestT12_HardeningCoversPhase13IntelligenceModules` | `intent` and `voiceintel` are present |
| `TestT12_CIAutoDiscoversPhase14Modules`, `TestT12_PRGoUsesWorkspaceDiscoveryWithNoAllowlist` | `pr-go.yml` derives its matrix from `go.work`, with no exclusions |

**Why it failed:** the count went from 17 to 18 with no recorded decision. That is the guard working as designed, not a defect in it.

## 3. What the module has today, and what the change adds

- **Already today**, through `go.work`, `pr-go.yml` gives it: build, vet, a single `-race` pass, a coverage artifact, golangci-lint and govulncheck.
- **The change adds** hardening's three extra gates:

| Gate | Hardening's exact command | Local result (2026-11-21, `0a513fe`) |
|---|---|---|
| Repeated shuffled race | `go test -race -count=5 -shuffle=on -timeout=30m ./...` | **PASS**, no data race (Linux container, go 1.26.10) |
| Coverage floor (60%) | `go test -count=1 -covermode=atomic -coverprofile=… ./...` | **81.8%**, above the floor |
| Benchmarks (recorded, not gated) | `go test -run '^$' -bench=. -benchmem -benchtime=100ms ./...` | **PASS**: the module has no benchmarks yet, so nothing is recorded |

## 4. Options

| Option | Change | Effect | Recommended |
|---|---|---|---|
| **A. Add it, with the guard updated in the same change** | `hardening.yml` +1 line; guard count 17 → 18 with the reason; a new pinning test `TestVA5_VoiceSessionIsInHardeningAllowlist` | The orchestrator gets the same gates as the rest of the AI plane | **Yes** |
| B. Keep it outside `AI_MODULES` | None | `pr-go` coverage only. No repeated race on the component whose correctness is concurrency | No |
| C. Weaken the guard (for example `>= 17`) | Test | Silently admits future additions with no analysis | **Rejected** |

## 5. The proposed change (option A), in full

The patch changes two files:
- `.github/workflows/hardening.yml`: `packages/go/voicesession` goes after `packages/go/voiceintel`, which it depends on, and before `services/go/voice`, which stays last.
- `services/go/voice/cmd/server/ci_wiring_test.go`:
  - `TestT12_HardeningAllowlistIsIntact`: 17 → 18. The message names the new entry and this record. The parse checks are unchanged.
  - New `TestVA5_VoiceSessionIsInHardeningAllowlist`: pins the entry, and also checks that `go.work` lists the module, so `pr-go` keeps gating it. Its failure message says removing it is a CI policy change.

**Regression evidence, with the patch applied temporarily:** all six CI wiring tests pass, including `TestT12_HardeningAllowlistIsIntact` at 18 and the new pin.

**Mutation evidence, by construction:**
- Remove the `hardening.yml` line and both the count test and the pin fail.
- Remove the module from `go.work` and the pin fails.

## 6. Decision requested

Option A was approved and applied: the patch, plus this record moved to DECIDED. All six CI wiring tests pass with it. Pushing it to CI remains a separate approval.
