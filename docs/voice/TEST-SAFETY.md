# Voice test safety: real providers only on purpose (VA-10.1)

**Ordinary test runs never invoke a real speech or model provider.** This holds with or without `-short`. The guard below enforces it in the voice module, which holds every provider adapter. `voicesession` and `providerconformance` use stand-ins only today; the guard does not scan them.

## Safe commands (what to run)

```
# The voice module, its adapters and the session (Go workspace at the repo root)
cd packages/go/voice        && go test -short ./...
cd packages/go/voicesession && go test ./...
cd packages/go/providerconformance && go test ./...

# Race detector (Linux, Docker): see the race helper in the VA notes
go test -race -short -count=3 -shuffle=on ./...
```

Keep `-short` on the voice module as a habit: it also skips the long stress tests. It is **no longer the safeguard**, though.

## The safeguard

- **One gate.** Every test that would invoke a real provider begins with `realprovider.Require(t, "<what>")`. That covers a real `whisper`, `whisper.cpp` or `piper` executable, a downloaded model, or a local or remote model service.
  - Since VA-10.2 the gate and the guard live in `packages/go/providerconformance/realprovider`, the provider test kit, so the three modules share one policy instead of drifting copies.
  - The package uses only the standard library and depends on no voice code.
  - `voice` and `voicesession` depend on `providerconformance` for their tests only.
- **Fails closed.** Without `VOICE_REAL_PROVIDER_TESTS=1` such a test does not run, and its skip message says what it would have invoked and how to opt in. `-short` also stops it, even with the opt-in.
- **Gated today:**
  - `whispercli`: `TestAdapter_RealToolProducesNoFabricatedTranscript`, `TestAdapter_RealToolTranscribesRealSpeech`, `TestAdapter_FailedChildIsReportedNotSilent` (the real Whisper tool);
  - `voice`: `TestE2E_LocalIntegration` (real whisper, Ollama and piper);
  - `ollama`: `TestProvider_RealDaemonAvailability`. **It used to run in every ordinary run, `-short` included, and query a local Ollama daemon.**
  - `piper`: `TestAdapter_RealRuntimeAvailability`. It only looks the binary up, but is gated with the rest.
- **The guard covers all three modules.** `realprovider.CheckModule` runs as a test in each of them, over the module's whole tree:
  - `voice`: `TestRealProviderGuard_VoiceModule`, at least 6 gated tests;
  - `voicesession`: `TestRealProviderGuard_VoicesessionModule`, none gated today;
  - `providerconformance`: `TestRealProviderGuard_ProviderconformanceModule`, none gated today.

  Each also fails if it parses fewer tests than a fixed floor set a little below its module's count (voice 400, voicesession 90, providerconformance 15), which would mean it is not scanning the module.
  - These functions are marked as reaching a real provider:
    - one that looks up or starts a provider executable by name (`exec.LookPath`, `exec.Command`, `exec.CommandContext` with `whisper`, `whisper-cli`, `whisper-cpp`, `whisper-stream`, `main`, `piper` or `ollama`);
    - one that uses Go's default HTTP client (`http.DefaultClient`, `http.Get`, `Post`, `Head`, `PostForm`).
  - So is every function that calls a marked function, or passes it on as a value, transitively.
  - Every marked `Test`, `Benchmark` or `Fuzz` function must begin with `Require`, or the suite fails. An `Example` has no `testing.TB` to gate, so a marked `Example` always fails (since the VA-10.2 review; before it, only `Test` functions were checked).
  - It found one more test: `TestE2E_MissingProviderFailsCleanly` looked for a real piper binary. It no longer does, and it runs in every ordinary run.
  - **Proof that a missing gate is caught** (`realprovider/testdata`): two fixtures hold the same eight functions and differ only in each one's first line, `realprovider.Require`. Seven reach a real provider:
    - a direct lookup;
    - a helper chain;
    - a helper passed as a value;
    - the default HTTP client;
    - a process started by name;
    - a benchmark and a fuzz test, each by a direct lookup.

    The guard passes the gated fixture and reports all seven in the other; the eighth is harmless and needs no gate. A third fixture proves a marked `Example` is reported and a lookalike name (`Examplelower`) is not an entry point. Live mutation checks, not committed, confirmed it on the real modules: an ungated lookup in `voicesession`, an ungated `http.Get` in `providerconformance`, and a removed gate in `voice` each failed their module's guard.
- **The guard's limits, stated plainly.** It recognises the ways the current tests reach providers. A new test reaching one another way would not be caught:
  - a provider built from its default configuration and pointed at the default local address with the provider's own client (`TestProvider_RealDaemonAvailability`'s probe takes this path; it is caught only through its `pulledModels` helper);
  - an executable named through a constant or a variable rather than a literal;
  - a helper outside a `_test.go` file, or in another package (taint is followed within one package's tests; a test in one module calling a test helper exported by another is not followed);
  - a network client other than Go's default.

  **Code review must hold the rule:** a test that touches anything real calls `Require` first. The adapters themselves refuse a relative executable path, so a bare name cannot fall back to `PATH` (whispercli, whisper.cpp, piper). Adapter tests use stand-ins built from source (whisper.cpp and piper) and `httptest` servers (Ollama); none needs a real provider.

## Opting in (never without approval)

Only where the owner has approved the provider (OD-17 for speech models, OD-5 for voices, the LLM category for models), deliberately, for named tests:

```
VOICE_REAL_PROVIDER_TESTS=1 go test -run TestAdapter_RealToolTranscribesRealSpeech ./providers/whispercli/
```

None of these approvals exists today. **No real-provider test has been run to verify the safeguard;** its proof is the guard and the gate's own tests (`internal/realprovider`).
