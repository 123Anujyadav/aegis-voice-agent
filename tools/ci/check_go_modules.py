"""Prove every Go module resolves, and is tidy, on its own go.mod.

go.work stitches the repository's Go modules together, and inside the
workspace a module can build although its go.mod is missing a requirement or
a replace, or carries a stale one: the workspace resolves it instead. pr-go
builds and tests in the workspace, so none of that shows there. This check
turns the workspace off and, for every module in the tree:

1. finds it: every go.mod under the repository, skipping hidden, testdata,
   vendor and node_modules directories, so a module nobody listed is still
   checked;
2. accounts for it: every module is in go.work or in OUTSIDE_WORKSPACE with
   its reason, every go.work entry has a go.mod, and every exception is real;
3. reads its go.mod (``go mod edit -json``) and requires the module path to
   be the repository path plus the directory;
4. requires every first-party requirement to have a replace, and every
   first-party replace to point at the directory holding that module;
5. runs ``go mod tidy -diff`` with GOWORK=off: the module resolves without
   the workspace, and its go.mod and go.sum are exactly what tidy would
   write. It never writes either file.

First-party module paths are not fetchable. So that a missing replace can
never be satisfied from the network instead, they are marked private and
their version-control fetches are disabled (GOPRIVATE, GOVCS).

    python3 -I tools/ci/check_go_modules.py [repository root] [--jobs N]

Exit status: 0 when every module passes, 1 when any fails, 2 when the check
itself cannot run (no Go, a Go older than 1.23, no go.work).
"""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
import re
import subprocess
import sys

FIRST_PARTY = "github.com/callscreen/callscreen-platform"

# Modules deliberately outside go.work, each with the reason. They are still
# checked; this only accounts for their absence from the workspace.
OUTSIDE_WORKSPACE = {
    "packages/go/speechproviders/google": (
        "ADR-0034 containment: in the workspace its dependencies would raise "
        "shared versions in other binaries (DEPENDENCY_AUDIT.md §15); "
        "speech-google.yml builds and tests it standalone"
    ),
}

SKIPPED_DIRS = frozenset({"testdata", "vendor", "node_modules"})
GO_VERSION = re.compile(r"^go(\d+)\.(\d+)")


class CheckError(Exception):
    """The check could not run at all (exit status 2)."""


@dataclass
class Result:
    """One module's problems; none means it passed."""

    module: str
    problems: list[str] = field(default_factory=list)


def discover(root: Path) -> list[str]:
    """Every directory under root holding a go.mod, relative and slash-separated."""
    found = []
    for current, dirs, files in os.walk(root):
        dirs[:] = sorted(d for d in dirs if not d.startswith(".") and d not in SKIPPED_DIRS)
        if "go.mod" in files:
            found.append(Path(current).relative_to(root).as_posix())
    return sorted(found)


def coverage_problems(modules: list[str], used: list[str], outside: dict[str, str]) -> list[Result]:
    """Account for every module: in go.work, or a listed exception, and no more."""
    have, in_work = set(modules), set(used)
    problems: dict[str, list[str]] = {}
    for m in sorted(have - in_work - set(outside)):
        problems.setdefault(m, []).append(
            "has a go.mod but is not in go.work and not in OUTSIDE_WORKSPACE "
            "(add it to go.work, or list it with the reason it stays out)"
        )
    for m in sorted(in_work - have):
        problems.setdefault(m, []).append("go.work uses this directory, but it has no go.mod")
    for m in sorted(outside):
        if m not in have:
            problems.setdefault(m, []).append(
                "listed in OUTSIDE_WORKSPACE, but there is no go.mod here (remove the stale entry)"
            )
        elif m in in_work:
            problems.setdefault(m, []).append(
                "listed in OUTSIDE_WORKSPACE, but go.work uses it (remove one of the two)"
            )
    return [Result(m, p) for m, p in sorted(problems.items())]


def go(args: list[str], cwd: Path, env: dict[str, str]) -> subprocess.CompletedProcess[str]:
    """Run the go command, capturing its output."""
    return subprocess.run(  # noqa: S603 - fixed program, arguments built here
        ["go", *args],  # noqa: S607 - the go on PATH is the toolchain under test
        cwd=cwd,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )


def standalone_env(base: dict[str, str]) -> dict[str, str]:
    """The environment every module is checked in: no workspace, no fetch of our paths."""
    env = dict(base)
    env["GOWORK"] = "off"
    pattern = FIRST_PARTY
    env["GOPRIVATE"] = ",".join(p for p in (pattern, base.get("GOPRIVATE", "")) if p)
    # The first matching GOVCS rule wins, so ours goes first.
    env["GOVCS"] = ",".join(p for p in (f"{pattern}:off", base.get("GOVCS", "")) if p)
    return env


def require_go(root: Path, env: dict[str, str]) -> None:
    """Fail the check, not each module, when Go is missing or predates tidy -diff."""
    try:
        out = go(["env", "GOVERSION"], root, env)
    except FileNotFoundError as e:
        msg = "the go command is not on PATH"
        raise CheckError(msg) from e
    m = GO_VERSION.match(out.stdout.strip())
    if out.returncode != 0 or not m:
        msg = f"cannot read the Go version: {out.stderr.strip() or out.stdout.strip()}"
        raise CheckError(msg)
    if (int(m[1]), int(m[2])) < (1, 23):
        msg = f"go mod tidy -diff needs Go 1.23 or later; this is {out.stdout.strip()}"
        raise CheckError(msg)


def workspace_uses(root: Path, env: dict[str, str]) -> list[str]:
    """The directories go.work uses, relative and slash-separated."""
    work = root / "go.work"
    if not work.is_file():
        msg = f"no go.work at {root}"
        raise CheckError(msg)
    out = go(["work", "edit", "-json", str(work)], root, env)
    if out.returncode != 0:
        msg = f"go.work does not parse: {out.stderr.strip()}"
        raise CheckError(msg)
    uses = json.loads(out.stdout).get("Use") or []
    return sorted(Path(os.path.normpath(u["DiskPath"])).as_posix() for u in uses)


def replace_problems(root: Path, module: str, mod: dict) -> list[str]:
    """First-party requirements need replaces; first-party replaces must point home."""
    problems = []
    replaced = {}
    for r in mod.get("Replace") or []:
        old, new = r["Old"]["Path"], r["New"]
        if not old.startswith(FIRST_PARTY + "/"):
            continue
        replaced[old] = new
        target = new["Path"]
        if new.get("Version") or not target.startswith(("./", "../")):
            problems.append(f"replaces {old} with {target}, not with a relative directory")
            continue
        target_dir = (root / module / target).resolve()
        try:
            want = FIRST_PARTY + "/" + target_dir.relative_to(root.resolve()).as_posix()
        except ValueError:
            problems.append(f"replaces {old} with {target}, outside the repository")
            continue
        if not (target_dir / "go.mod").is_file():
            problems.append(f"replaces {old} with {target}, which has no go.mod")
        elif want != old:
            problems.append(f"replaces {old} with {target}, which holds {want}")
    for r in mod.get("Require") or []:
        path = r["Path"]
        if path.startswith(FIRST_PARTY + "/") and path not in replaced:
            problems.append(
                f"requires {path} without a replace: it resolves only inside the workspace"
            )
    return problems


def check_module(root: Path, module: str, env: dict[str, str]) -> Result:
    """Every per-module check, collecting all problems rather than stopping at one."""
    result = Result(module)
    where = root / module
    parsed = go(["mod", "edit", "-json"], where, env)
    if parsed.returncode != 0:
        result.problems.append(f"go.mod does not parse: {parsed.stderr.strip()}")
        return result
    mod = json.loads(parsed.stdout)
    path = (mod.get("Module") or {}).get("Path", "")
    if path != f"{FIRST_PARTY}/{module}":
        result.problems.append(f"declares module {path!r}; want {FIRST_PARTY}/{module}")
    result.problems.extend(replace_problems(root, module, mod))
    tidy = go(["mod", "tidy", "-diff"], where, env)
    if tidy.returncode != 0:
        detail = "\n".join(s for s in (tidy.stdout.strip(), tidy.stderr.strip()) if s)
        result.problems.append(
            "GOWORK=off go mod tidy -diff failed: the module does not resolve on its own, "
            "or go.mod/go.sum differ from what tidy writes (run it there without -diff):\n" + detail
        )
    return result


def check(
    root: Path,
    jobs: int,
    base_env: dict[str, str],
    outside: dict[str, str] | None = None,
) -> tuple[list[str], list[Result]]:
    """The modules found, and every result: failures first, each in a stable order."""
    env = standalone_env(base_env)
    require_go(root, env)
    modules = discover(root)
    if not modules:
        msg = f"no go.mod found under {root}"
        raise CheckError(msg)
    exceptions = OUTSIDE_WORKSPACE if outside is None else outside
    results = coverage_problems(modules, workspace_uses(root, env), exceptions)
    with ThreadPoolExecutor(max_workers=max(1, jobs)) as pool:
        results += pool.map(lambda m: check_module(root, m, env), modules)
    return modules, [r for r in results if r.problems] + [r for r in results if not r.problems]


def annotation(text: str) -> str:
    """Escape a GitHub Actions workflow-command message."""
    return text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def main(argv: list[str] | None = None) -> int:
    """Check every module; print each failure with the module it belongs to."""
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("root", nargs="?", default=".", type=Path)
    parser.add_argument("--jobs", type=int, default=min(4, os.cpu_count() or 1))
    args = parser.parse_args(argv)
    root = args.root.resolve()
    try:
        modules, results = check(root, args.jobs, dict(os.environ))
    except CheckError as e:
        sys.stderr.write(f"check_go_modules: {e}\n")
        return 2
    failed = [r for r in results if r.problems]
    in_github = os.environ.get("GITHUB_ACTIONS") == "true"
    for r in failed:
        for p in r.problems:
            sys.stdout.write(f"FAIL {r.module}: {p}\n")
            if in_github:
                first = annotation(p.split("\n", 1)[0])
                sys.stdout.write(
                    f"::error file={r.module}/go.mod,title=Go module independence::{first}\n"
                )
    passed = len(set(modules) - {r.module for r in failed})
    sys.stdout.write(
        f"{len(modules)} modules checked standalone (GOWORK=off): "
        f"{passed} passed, {len(failed)} with problems\n"
    )
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
