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

- **One gate.** Every test that would invoke a real provider begins with `realprovider.Require(t, "<what>")` (`packages/go/voice/internal/realprovider`). That covers a real `whisper`, `whisper.cpp` or `piper` executable, a downloaded model, or a local or remote model service.
- **Fails closed.** Without `VOICE_REAL_PROVIDER_TESTS=1` such a test does not run, and its skip message says what it would have invoked and how to opt in. `-short` also stops it, even with the opt-in.
- **Gated today:**
  - `whispercli`: `TestAdapter_RealToolProducesNoFabricatedTranscript`, `TestAdapter_RealToolTranscribesRealSpeech`, `TestAdapter_FailedChildIsReportedNotSilent` (the real Whisper tool);
  - `voice`: `TestE2E_LocalIntegration` (real whisper, Ollama and piper);
  - `ollama`: `TestProvider_RealDaemonAvailability`. **It used to run in every ordinary run, `-short` included, and query a local Ollama daemon.**
  - `piper`: `TestAdapter_RealRuntimeAvailability`. It only looks the binary up, but is gated with the rest.
- **The guard.** `TestGuard_EveryTestThatCanReachARealProviderIsGated` parses every test file in the voice module.
  - These functions are marked as reaching a real provider:
    - one that looks up or starts a provider executable by name (`exec.LookPath`, `exec.Command`, `exec.CommandContext` with `whisper`, `whisper-cli`, `whisper-cpp`, `whisper-stream`, `main`, `piper` or `ollama`);
    - one that uses Go's default HTTP client (`http.DefaultClient`, `http.Get`, `Post`, `Head`, `PostForm`).
  - So is every function that calls a marked function, or passes it on as a value, transitively.
  - Every marked `Test` must begin with `Require`, or the suite fails.
  - It found one more test: `TestE2E_MissingProviderFailsCleanly` looked for a real piper binary. It no longer does, and it runs in every ordinary run.
  - Removing a gate fails the guard; this was checked by mutation.
- **The guard's limits, stated plainly.** It recognises the ways the current tests reach providers. A new test reaching one another way would not be caught:
  - a provider built from its default configuration and pointed at the default local address with the provider's own client (`TestProvider_RealDaemonAvailability`'s probe takes this path; it is caught only through its `pulledModels` helper);
  - an executable named through a constant or a variable rather than a literal;
  - a helper outside a `_test.go` file, or in another package (taint is followed within one package's tests);
  - a network client other than Go's default.

  **Code review must hold the rule:** a test that touches anything real calls `Require` first. The adapters themselves refuse a relative executable path, so a bare name cannot fall back to `PATH` (whispercli, whisper.cpp, piper). Adapter tests use stand-ins built from source (whisper.cpp and piper) and `httptest` servers (Ollama); none needs a real provider.

## Opting in (never without approval)

Only where the owner has approved the provider (OD-17 for speech models, OD-5 for voices, the LLM category for models), deliberately, for named tests:

```
VOICE_REAL_PROVIDER_TESTS=1 go test -run TestAdapter_RealToolTranscribesRealSpeech ./providers/whispercli/
```

None of these approvals exists today. **No real-provider test has been run to verify the safeguard;** its proof is the guard and the gate's own tests (`internal/realprovider`).
