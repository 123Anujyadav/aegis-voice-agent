# Go Module Independence

**VA-10.3, extended in VA-10.4 (2026-11-27).** Every Go module must resolve, be tidy, and build and vet on its own `go.mod`, with the workspace off. This page records how that is checked, in CI and locally, and the state of every module. Since VA-10.4 the same module discovery is also the Taskfile's one list of Go modules (§4a).

## 1. Why the workspace hides this

`go.work` stitches the repository's Go modules together so that a change in one is seen at once by every module that uses it. Inside the workspace, Go resolves first-party modules from `go.work` itself. So a module still builds when its `go.mod`:
- is missing a requirement or a `replace`;
- carries a requirement it no longer uses;
- marks a direct dependency as indirect, or the reverse.

pr-go's build, vet, test and lint jobs all run in the workspace, so none of that showed there. `go.work`'s header has long said that CI uses `GOWORK=off` to prove each `go.mod` is self-sufficient. Before VA-10.3 no workflow did that, except `speech-google.yml` for its one module.

It mattered in practice:
- **VA-10.2:** `voice` gained a test-only requirement on `providerconformance`. Two modules that depend on `voice`, `voiceintel` and `services/go/voice`, then stopped resolving on their own, because a dependency's `replace` lines are ignored. Their builds still passed (lazy loading) and so did the workspace. Only `go mod tidy` showed it. Fixed in `6b56dcc`.
- **VA-10.3:** the first full check found five more modules out of step with their imports. Each had been that way since the repository was first committed (see §6).

## 2. What is checked

`tools/ci/check_go_modules.py` (standard library only) runs these checks, and reports every failure with the module it belongs to:

1. **Discovery.** It finds every `go.mod` under the repository, not just those named in `go.work`, so a new module nobody listed is still checked. It skips hidden directories (`.git`, `.github`, `.claude`), `testdata`, `vendor` and `node_modules`.
2. **Accounting.** Each module is either in `go.work` or in the script's `OUTSIDE_WORKSPACE` table with its reason. The check also fails on:
   - a `go.work` entry with no `go.mod`;
   - an exception for a module that no longer exists;
   - an exception for a module that is also in `go.work`.
3. **The go.mod parses** (`go mod edit -json`). A malformed one is reported against its module, and the module's path must be the repository path plus its directory.
4. **First-party requirements are replaced.**
   - Every requirement on a `github.com/callscreen/callscreen-platform/...` module has a `replace` to a relative directory.
   - Every such `replace` points at a directory whose `go.mod` declares that module.
   - Every such `replace` is for a module in the module graph (`go list -m all`). `go mod tidy` keeps a `replace` nothing needs, so tidy alone would not catch a stale one.
5. **`go mod tidy -diff` with `GOWORK=off`.** The module resolves without the workspace, and its `go.mod` and `go.sum` are exactly what `go mod tidy` would write. `-diff` never writes either file. On failure, the diff or the resolution error is printed under the module's name.
6. **With `--build` (VA-10.4; CI always passes it): `go build` and `go vet`, with `GOWORK=off` and `-mod=readonly`.**
   - The build's output goes to the null device. Where `./...` is a single main package, as in most services, `go build` would otherwise write a binary into the module directory.
   - Vet also compiles the tests. It is not run when the build has failed, and the report says so.
   - Each failure is labelled `go build` or `go vet` and filed under its module, so a module that builds but fails vet can be told apart from one that doesn't build at all.

### What each check proves, and what it does not

| Check | Proves | Does not prove |
|---|---|---|
| `GOWORK=off go mod tidy -diff` | The module's dependency metadata is complete and exact. Every module it needs resolves from its own `go.mod` (and the replaces above). `go.mod` and `go.sum` are what tidy would write, considering every package, test, build tag and platform. | That anything compiles: tidy does not type-check. |
| `GOWORK=off go build -o <null> ./...` | Every non-test package compiles, and main packages link, for the host platform, from the module's own `go.mod`. | Tests compile; other platforms or build tags; anything about behaviour. |
| `GOWORK=off go vet ./...` | Packages and their tests compile, and vet's default analysers (printf, copylocks, unreachable code and so on) find nothing. | That the tests pass; lint (golangci-lint, pr-go's `lint` job); other platforms. |
| `go test -short ./...` (not in this job) | The fast tests pass. pr-go's `build-test` job runs the full suite with `-race`, in the workspace. | Standalone resolution: those jobs run in the workspace, which is why this job exists. |

So `go mod tidy -diff` checks the metadata, and `go build` and `go vet` check that the code compiles from that metadata. A module can fail one and pass the other. In the tests:
- a compile error passes tidy and fails the build;
- a printf mistake in a test file passes the build and fails vet.

**No first-party path is ever fetched.** For every module, the check puts the first-party path first in `GOPRIVATE`, `GONOPROXY` and `GONOSUMDB`, so the module proxy and checksum database are never asked for it. It also turns off version-control fetches for it (`GOVCS=<path>:off`). It starts from those settings as `go env` reports them, so a `go env -w` setting, or a `GONOPROXY` a developer set, is kept but can't take the first-party path out.

A missing `replace` therefore fails at once with `GOVCS disallows using git...`, even with the default module proxy enabled. It can never be satisfied from the network if someone publishes something at that path. Any `GOWORK` the caller set is overridden.

**Exit status:**
- `0`: every module passes;
- `1`: any module fails;
- `2`: the check cannot run at all: no `go`, a Go older than 1.23 (`tidy -diff` arrived in 1.23), or no readable `go.work`.

It never reports a pass for a module it did not check.

## 3. In CI

pr-go has a job, `module-independence` ("Go modules resolve standalone"). It is one job, not a matrix, so all modules share one module cache and the run gives one list of failures.
- **Toolchain:** setup-go installs the pinned `GO_VERSION` (`GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly`), with the cache keyed on every `go.sum`.
- **The check's own tests run first,** with `GO_MODULE_CHECK_REQUIRE_GO=1`, so the tests that need Go fail there rather than skip.
- **Then the check:** `python3 -I tools/ci/check_go_modules.py . --build`, which runs tidy, build and vet in every module. The timeout is 35 minutes: a cold standalone build and vet of all 53 modules took about 7 minutes in a local Linux container (evalstore 105 s, google 76 s), before tidy and the downloads a fresh runner needs.
- **The tests it runs first** are `check_go_*_test.py`: the check's own, and those of the Taskfile and this workflow (§7).
- **Triggers:** it runs whenever pr-go runs: any change under `packages/go/**` or `services/go/**`, to `go.work` or `go.work.sum`, to the check or its tests (`tools/ci/check_go_*_test.py`), or to `pr-go.yml`. A change to `Taskfile.yml` alone does not trigger pr-go. The Taskfile tests still run in ci-gate, which runs every `tools/ci` test on every pull request.
- **Annotations:** in GitHub Actions each failure is also written as an `::error` annotation on the module's `go.mod`.

ci-gate already waits for and judges every job of every workflow a pull request triggers, so the new job needs no registration. ci-gate also runs every `tools/ci/*_test.py`, so the check's tests run there as well. They skip there if the runner has no Go 1.23 or later, and pr-go covers them.

Branch protection and repository settings are unchanged. **As of VA-10.4, this job has been validated locally only. It has not run on GitHub Actions yet** (§8). That needs an approved push.

## 4. Running it locally

```sh
task go:mod:check                                     # tidy, build and vet, as CI
# or, from the repository root:
python3 -I tools/ci/check_go_modules.py . --build     # Windows: python -I ...
python3 -I tools/ci/check_go_modules.py .             # tidy only: quicker
python3 -I tools/ci/check_go_modules.py . --jobs 8    # parallelism; default min(4, CPUs)
```

Offline, set `GOPROXY=off`, and modules whose external dependencies are already in the module cache are checked without the network. To fix a failing module, run `GOWORK=off go mod tidy` in its directory, then review the diff. Do not take tidy's output blindly; see §5.

The check's tests:

```sh
GO_MODULE_CHECK_REQUIRE_GO=1 python3 -I -m unittest discover -s tools/ci -p 'check_go_*_test.py' -v
```

## 4a. The Taskfile's module list (VA-10.4)

**Before:** the Taskfile had its own `GO_MODULES` list, kept by hand. It had fallen to 11 of the 53 modules, so `task go:build`, `go:test`, `go:test:short`, `go:vet`, `go:tidy`, `go:vuln` and `go:lint` checked about a fifth of the repository.

**After:** there is no second list. Every one of those tasks runs through `check_go_modules.py --each <command>`, which uses the same discovery and accounting as the CI check:
- **New modules:** a module added anywhere in the tree is included without editing the Taskfile.
- **Clear failures:** if a module is neither in `go.work` nor a listed exception, or a `go.work` entry has no `go.mod`, the task fails before running anything and names the cause. It never falls back to a partial list.
- **Order:** modules run in path order, so `packages/go` comes before `services/go` and a shared library fails before the services that would repeat its failure. Within each directory the order is alphabetical; the old list's hand-made dependency order is not kept.
- **Stops at the first failure,** as before, and names the module: `FAIL <module>: <command> exited <n>`.
- **Finds the program as a shell would:** once, before running anything. On Windows that includes a `.cmd` or `.bat` shim, which an npm-installed tool uses. A program that isn't found fails before any module runs.
- **The command comes last,** after `--each`, verbatim, so it may contain `--`. `--build` and `--jobs` belong to the check and are refused alongside `--list` or `--each`.
- **The workspace, except for the exception.** Modules in `go.work` run in the workspace, as before. A module kept out of it (`speechproviders/google`) runs with `GOWORK=off`, because the workspace would refuse it.
- **`task go:vuln`** now runs the installed `govulncheck`, the one its precondition checks for. It used to `go run golang.org/x/vuln/cmd/govulncheck`, which failed in every module, because none requires `x/vuln` and `GOFLAGS` is `-mod=readonly`. It was already broken before VA-10.4, and the review of VA-10.4 found it. `govulncheck` isn't installed here, so the task has not been run locally; pr-go's `vulnerabilities` job is unchanged.
- **`task go:build`** now sends its output to the null device (`NUL` on Windows, `/dev/null` elsewhere), for the reason in §2 step 6. On Linux and macOS nothing in `.gitignore` covers a `server` binary, so the old behaviour could leave an untracked binary in each service.

```sh
task go:modules              # print the list (53 modules)
task go:vet                  # go vet in every module: 53, not 11
python3 -I tools/ci/check_go_modules.py . --list
python3 -I tools/ci/check_go_modules.py . --each go test -short ./...
```

Verified locally:
- `task go:modules` prints the same 53 modules as `--list`;
- `task go:vet` and `task go:build` pass in all 53 modules and leave no file behind.

## 5. Rules for go.mod changes

- **A new module** goes in `go.work`. A module that must stay out goes in `OUTSIDE_WORKSPACE` instead, with its reason, reviewed like any `tools/ci` change. It is still checked standalone.
- **A first-party requirement** always comes with a relative `replace`, in the module itself. Also add a `replace` for any first-party module its dependencies require, including test-only ones, because a dependency's own `replace` lines are ignored. Tidy and this check tell you which.
- **Workspace-only dependencies are not supported.** There is no intended case where a module should resolve only through `go.work`. If one ever arises, the smallest safe solution is still a relative `replace`. Changing the check to allow it would need an explicit, reasoned exception, reviewed as a CI change.
- **Do not edit a go.mod by hand just to make the check pass.** Find out why tidy disagrees. A requirement tidy wants to drop may hint at an import that was meant to exist. A module's tests can make a requirement direct.
- **Never invent versions or publish packages.** First-party modules stay at `v0.0.0` behind relative replaces until the repository is published (see `go.work`).

## 6. State when introduced (VA-10.3)

53 modules: 52 in `go.work`, and `packages/go/speechproviders/google` outside it on purpose.
- **Before:** 48 passed. Five failed tidy, all unchanged since the repository was first committed (`acaceae`, 2026-08-16):
  - `redis`, `integrations` and `outbox` required `packages/go/platform`, which none of them imports;
  - `persistence` required `platform` and `repository`, which it does not import, and listed `eventbus` as direct although only `outbox` imports it;
  - `audiobridge` listed `runtime` as indirect although `bridge_test.go` imports it.
- **The fix (`3fb4415`):** tidy's correction for each, checked first:
  - each import was confirmed by grep;
  - the five modules and their dependents build and vet both in the workspace and standalone;
  - no code or import changed.
- **Stale replaces (VA-10.3 review fix):** the review then found that tidy keeps a `replace` nothing needs, and the check gained the module-graph rule above. That rule flagged seven replaces, all removed:
  - `platform` in `redis`, `integrations`, `outbox` and `persistence`, and `repository` in `persistence`, left over from the requirements above;
  - `telephony` in `voiceintel` and `services/go/voice`, which VA-10.2e (`6b56dcc`) had added alongside the `providerconformance` replace. Go's pruned module graph never loads `telephony` for these modules: it is required only by `providerconformance`, which they reach two levels down. The `providerconformance` replace is still needed and stays.

  Each module still builds, vets and passes `go test -short` standalone, and builds and vets in the workspace.
- **After:** all 53 pass.
- **Standalone build and vet (VA-10.4):** all 53 modules pass `GOWORK=off go build` and `go vet` (`-mod=readonly`), on Windows (Go 1.26.5) and on a clean Linux checkout (Go 1.26.10 container), offline. **No module needs special build treatment**: none needs cgo, a build tag, a platform restriction or its own toolchain. Every `go` directive is at or below CI's `GO_VERSION`, and no module has a `toolchain` line, which `GOTOOLCHAIN=local` requires.

Every module resolves standalone (`go list -m all`). Every first-party requirement is replaced, every first-party replace is in the module graph, every module path matches its directory, and every `go.work` entry has a `go.mod`.

### Exceptions

| Module | Outside go.work because | Checked standalone |
|---|---|---|
| `packages/go/speechproviders/google` | ADR-0034 containment: in the workspace its dependencies would raise shared versions in other binaries (DEPENDENCY_AUDIT.md §15) | Yes. Here, and built and tested by `speech-google.yml` |

### Inventory

Counts are of `require` lines in each `go.mod` (direct and indirect). Every first-party requirement has a relative `replace`. Some modules also replace a first-party module that is in their module graph only through a dependency. `voice`, for example, replaces `telephony`, which its direct requirement `providerconformance` requires.

| Module (directory) | go | First-party requirements (all replaced) | External requirements | In go.work |
|---|---|---|---|---|
| `packages/go/accesstoken` | 1.25.0 | 0 | 0 | yes |
| `packages/go/aiproviders` | 1.25.0 | 6 | 0 | yes |
| `packages/go/audiobridge` | 1.25.0 | 5 | 0 | yes |
| `packages/go/audiointel` | 1.25.0 | 3 | 0 | yes |
| `packages/go/contracts-go` | 1.23.0 | 0 | 1 | yes |
| `packages/go/conversation` | 1.25.0 | 2 | 0 | yes |
| `packages/go/correlation` | 1.25.0 | 6 | 0 | yes |
| `packages/go/dpop` | 1.25.0 | 1 | 0 | yes |
| `packages/go/evalstore` | 1.25.0 | 3 | 6 | yes |
| `packages/go/evalsubjects` | 1.25.0 | 7 | 0 | yes |
| `packages/go/evaluation` | 1.25.0 | 2 | 0 | yes |
| `packages/go/eventbus` | 1.23.0 | 0 | 0 | yes |
| `packages/go/governance` | 1.25.0 | 2 | 0 | yes |
| `packages/go/integrations` | 1.23.0 | 1 | 0 | yes |
| `packages/go/intent` | 1.25.0 | 3 | 0 | yes |
| `packages/go/media` | 1.25.0 | 2 | 0 | yes |
| `packages/go/memory` | 1.25.0 | 2 | 0 | yes |
| `packages/go/metrics` | 1.25.0 | 0 | 0 | yes |
| `packages/go/metricsexport` | 1.25.0 | 1 | 0 | yes |
| `packages/go/middleware` | 1.25.0 | 5 | 0 | yes |
| `packages/go/outbox` | 1.23.0 | 1 | 0 | yes |
| `packages/go/persistence` | 1.23.0 | 2 | 0 | yes |
| `packages/go/pgshared` | 1.25.0 | 2 | 6 | yes |
| `packages/go/platform` | 1.23.0 | 0 | 0 | yes |
| `packages/go/providerconformance` | 1.25.0 | 5 | 0 | yes |
| `packages/go/redis` | 1.23.0 | 0 | 0 | yes |
| `packages/go/repository` | 1.23.0 | 0 | 0 | yes |
| `packages/go/runtime` | 1.25.0 | 1 | 0 | yes |
| `packages/go/speech` | 1.25.0 | 3 | 0 | yes |
| `packages/go/speechproviders/deepgram` | 1.25.0 | 6 | 1 | yes |
| `packages/go/speechproviders/google` | 1.26.0 | 6 | 33 | **no** (exception) |
| `packages/go/telemetry` | 1.25.0 | 3 | 0 | yes |
| `packages/go/telephony` | 1.25.0 | 2 | 0 | yes |
| `packages/go/toolruntime` | 1.25.0 | 2 | 0 | yes |
| `packages/go/voice` | 1.25.0 | 9 | 0 | yes |
| `packages/go/voiceintel` | 1.25.0 | 10 | 0 | yes |
| `packages/go/voicesession` | 1.25.0 | 10 | 0 | yes |
| `services/go/analytics` | 1.23.0 | 1 | 0 | yes |
| `services/go/billing` | 1.23.0 | 1 | 0 | yes |
| `services/go/cognitive-reasoning` | 1.23.0 | 1 | 0 | yes |
| `services/go/compliance` | 1.23.0 | 1 | 0 | yes |
| `services/go/consumer` | 1.23.0 | 1 | 0 | yes |
| `services/go/contacts-sync` | 1.23.0 | 1 | 0 | yes |
| `services/go/edge-api` | 1.25.0 | 10 | 6 | yes |
| `services/go/family` | 1.23.0 | 1 | 0 | yes |
| `services/go/fraud-detection` | 1.23.0 | 1 | 0 | yes |
| `services/go/identity` | 1.25.0 | 10 | 10 | yes |
| `services/go/media-relay` | 1.23.0 | 1 | 0 | yes |
| `services/go/notification-fanout` | 1.23.0 | 1 | 0 | yes |
| `services/go/session-orchestrator` | 1.23.0 | 1 | 0 | yes |
| `services/go/speech-streaming` | 1.23.0 | 1 | 0 | yes |
| `services/go/telephony-gateway` | 1.25.0 | 3 | 16 | yes |
| `services/go/voice` | 1.25.0 | 12 | 0 | yes |

## 7. Tests (regression coverage)

`tools/ci/check_go_modules_test.py` has 41 tests, standard library only, and makes no network calls. The tests that need Go build throwaway module trees with `GOPROXY=off` and `GOTOOLCHAIN=local`. They cover:
- **Discovery:** nested modules are found; hidden, `testdata`, `vendor` and `node_modules` directories are skipped; a directory that cannot be read stops the check.
- **Accounting:** a new module missing from `go.work`; a `go.work` entry without a `go.mod`; a `go.work` entry under a skipped directory, which gets its own message; stale and contradictory exceptions; every exception has a reason.
- **Environment:**
  - the caller's `GOWORK` is overridden;
  - ours goes first in `GOPRIVATE`, `GONOPROXY`, `GONOSUMDB` and `GOVCS`, keeping the caller's settings behind it, including one from a go env file;
  - annotations and their properties cannot spill past one line.
- **With Go:**
  - a clean tree passes;
  - a stale requirement and a missing requirement each fail tidy;
  - **workspace-only resolution:** the test first proves the module builds in the workspace, then that the check fails it, even when the caller's `GOWORK` names the workspace;
  - the refusal of a workspace-only dependency is the `GOVCS` rule's, not merely `GOPROXY=off`'s;
  - a `replace` pointing at the wrong module, a stale `replace`, a module path that doesn't match its directory, and a `go.mod` at the repository root are reported;
  - a module in `OUTSIDE_WORKSPACE` is still tidied: it fails with drift and passes without it;
  - a malformed `go.mod` is reported against its module;
  - a module missing from `go.work`, and a `go.work` entry without a `go.mod`, are reported;
  - no `go.work` is an error, not a pass;
  - the check never writes a `go.mod`;
  - the command line exits 1 and names the module, and in GitHub Actions also writes a one-line annotation on that module's `go.mod`.
- **Build and vet (VA-10.4):**
  - a clean tree builds and vets;
  - a compile error passes tidy but fails the build, under its module and under the module that imports it, and vet is reported as not run;
  - a vet error in a test file alone fails vet only;
  - the command line exits 1 on a vet failure;
  - a workspace-only dependency fails the build as well as tidy;
  - the build leaves a single-main module's directory unchanged, and fails without `-o` (checked by mutation).
- **The module list and `--each` (VA-10.4):**
  - a new module and an exception are both listed;
  - an unaccounted module makes `--list` exit 2 with no list and its name on stderr;
  - `--each` runs in the workspace except for the exception, which gets `GOWORK=off`;
  - it stops at the first failure and names the module;
  - a missing program is reported before anything runs;
  - a program is found as a shell would find it (a `.cmd` shim on Windows);
  - a command containing `--` is taken verbatim, and check options are refused with `--list` and `--each`.

`tools/ci/check_go_ci_config_test.py` (VA-10.4) has 11 tests of how the repository uses the check. It reads files as text and uses ci-gate's own trigger parser, because the ci-gate job has no YAML library.
- **Taskfile:**
  - no hand-kept module list, one per line or inline, and no Go task loops over a variable;
  - every Go task goes through `--each`, `go:build` writes to the null device, `go:modules` lists and `go:mod:check` builds;
  - the list is every module, has more than 11, and includes the exception;
  - `task go:modules` prints the same list. This needs go-task (Taskwarrior, also called `task`, is told apart), so it runs where go-task is installed, not in CI.
- **pr-go's job:**
  - every step is present, nothing can skip or soften it (`if:`, `continue-on-error`, `needs:`, `|| true`), and each `run` is one command, so its exit status is the step's;
  - the cache covers every `go.sum` and the timeout is at least 30 minutes;
  - its actions are pinned like the rest of the file;
  - one `GO_VERSION` across every workflow, at or above every module's `go` directive, and no `toolchain` lines;
  - every `${{ }}` expression is closed and names a known context or function;
  - ci-gate starts pr-go for the check, both test files, the Google module and `go.work`;
  - ci-gate does not treat the job as advisory.

Live mutations, not committed, each failed these tests: putting back an 11-module `GO_MODULES` list, and removing `--build` from the job.

There was also a live mutation check, not committed. Dropping `voiceintel`'s `providerconformance` replace, the VA-10.2 defect, failed the real repository's check: `voiceintel` only, exit 1, with the GOVCS message. Restoring the file made it pass again.

## 8. Limits

- **Validated locally, not on GitHub Actions.** The script and its tests ran:
  - on Windows with Go 1.26.5;
  - on a clean Linux checkout of the committed tree (`git archive`, in the `golang:1.26.10-bookworm` container), offline, against a read-only module cache. The job's two steps passed (49 tests, the one Task test skipped; 53 modules for tidy, build and vet), and the checkout was unchanged afterwards apart from Python's `__pycache__`.

  The job's first real run will be the first time it downloads dependencies from the proxy, and builds with a cold cache, on a clean runner.
- **actionlint has not been run.** It is not installed here, and no copy exists in the Go module cache or in local Docker images. Downloading one was not authorised. In its place:
  - the workflow parses as YAML (PyYAML, locally);
  - `check_action_pins.py` passes;
  - `check_go_ci_config_test.py` covers the job's structure, expressions, versions and triggers.

  The workflow-lint job (actionlint with shellcheck) will check it on the first push. This is an outstanding validation item.
- **Build and vet run for the host platform only** (linux/amd64 in CI). A file behind another platform's build tag is resolved by tidy, but not compiled.
- **Other build tags and platforms.** `go mod tidy` considers every build tag except `ignore` and every platform, so a dependency used by only one platform is still covered.
- **pr-go's other jobs still take their matrix from `go.work`.** That is correct for jobs that run in the workspace. The module kept out of it is built and tested by `speech-google.yml`, and checked standalone by this job.
- **Task is not installed in CI.** The Taskfile is checked there by the text tests in §7, and the real `task go:modules` test runs locally.
- **A module under a skipped directory** (a hidden directory, `testdata`, `vendor` or `node_modules`), **or reached only through a symbolic link**, is not discovered. That is deliberate: it keeps out other worktrees under `.claude/` and test fixtures. If `go.work` lists such a module, the check fails and names the cause. If nothing lists it, it is not checked.
