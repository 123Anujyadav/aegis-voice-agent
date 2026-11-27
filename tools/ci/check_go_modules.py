"""Prove every Go module resolves, is tidy, and builds on its own go.mod.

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
4. requires every first-party requirement to have a replace, every
   first-party replace to point at the directory holding that module, and
   every first-party replace to be for a module in the module graph (tidy
   keeps a stale replace, so it is checked here);
5. runs ``go mod tidy -diff`` with GOWORK=off: the module resolves without
   the workspace, and its go.mod and go.sum are exactly what tidy would
   write. It never writes either file;
6. with ``--build``, runs ``go build ./...`` and ``go vet ./...`` with
   GOWORK=off and ``-mod=readonly``: every package, and with vet every test,
   compiles from the module's own go.mod alone.

First-party module paths are not fetchable. So that a missing replace can
never be satisfied from the network instead, they are put first in
GOPRIVATE, GONOPROXY and GONOSUMDB, as Go reports them (so `go env -w`
settings are kept), and their version-control fetches are disabled (GOVCS).

    python3 -I tools/ci/check_go_modules.py [root] [--jobs N] [--build]

The same discovery is the repository's one list of Go modules, for the
Taskfile and anyone else:

    python3 -I tools/ci/check_go_modules.py [root] --list
    python3 -I tools/ci/check_go_modules.py [root] --each go vet ./...

``--list`` prints every module, one per line. ``--each`` runs a command in
every module directory in that order, stopping at the first failure and
naming its module: in the workspace for a module in go.work, as go.work
intends, and with GOWORK=off for one in OUTSIDE_WORKSPACE, which the
workspace would refuse. Both fail, naming the cause, when a module is not
accounted for (step 2).

Exit status: 0 when every module passes, 1 when any fails, 2 when the check
itself cannot run (no Go, a Go older than 1.23, no go.work).
"""

from __future__ import annotations

import argparse
from collections.abc import Callable
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
from typing import TextIO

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
# The settings that decide whether a module path is fetched, and how.
FETCH_SETTINGS = ("GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOVCS")
GO_VERSION = re.compile(r"^go(\d+)\.(\d+)")


class CheckError(Exception):
    """The check could not run at all (exit status 2)."""


@dataclass
class Result:
    """One module's problems; none means it passed."""

    module: str
    problems: list[str] = field(default_factory=list)


def _unreadable(e: OSError) -> None:
    msg = f"cannot read {e.filename}: {e.strerror}"
    raise CheckError(msg)


def discover(root: Path) -> list[str]:
    """Every directory under root holding a go.mod, relative and slash-separated.

    Symbolic links to directories are not followed, as Go does not follow them
    either; a directory that cannot be read stops the check.
    """
    found = []
    for current, dirs, files in os.walk(root, onerror=_unreadable):
        dirs[:] = sorted(d for d in dirs if not d.startswith(".") and d not in SKIPPED_DIRS)
        if "go.mod" in files:
            found.append(Path(current).relative_to(root).as_posix())
    return sorted(found)


def coverage_problems(
    modules: list[str],
    used: list[str],
    outside: dict[str, str],
    has_go_mod: Callable[[str], bool] = lambda _: False,
) -> list[Result]:
    """Account for every module: in go.work, or a listed exception, and no more."""
    have, in_work = set(modules), set(used)
    problems: dict[str, list[str]] = {}
    for m in sorted(have - in_work - set(outside)):
        problems.setdefault(m, []).append(
            "has a go.mod but is not in go.work and not in OUTSIDE_WORKSPACE "
            "(add it to go.work, or list it with the reason it stays out)"
        )
    for m in sorted(in_work - have):
        if has_go_mod(m):
            problems.setdefault(m, []).append(
                "go.work uses this directory, but the check cannot discover its go.mod: it is "
                "under a hidden, testdata, vendor or node_modules directory, or a symbolic link"
            )
        else:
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


def standalone_env(
    base: dict[str, str], configured: dict[str, str] | None = None
) -> dict[str, str]:
    """The environment every module is checked in: no workspace, no fetch of our paths.

    configured is the fetch settings as Go reports them (go env, which includes
    a go env file and GONOPROXY's default from GOPRIVATE); ours go first in
    each, so a caller's setting can narrow nothing.
    """
    current = {**base, **(configured or {})}
    env = dict(base)
    env["GOWORK"] = "off"
    for key in ("GOPRIVATE", "GONOPROXY", "GONOSUMDB"):
        env[key] = ",".join(p for p in (FIRST_PARTY, current.get(key, "")) if p)
    # The first matching GOVCS rule wins, so ours goes first.
    env["GOVCS"] = ",".join(p for p in (f"{FIRST_PARTY}:off", current.get("GOVCS", "")) if p)
    return env


def fetch_settings(root: Path, env: dict[str, str]) -> dict[str, str]:
    """GOPRIVATE, GONOPROXY, GONOSUMDB and GOVCS as the go command would use them."""
    out = go(["env", "-json", *FETCH_SETTINGS], root, env)
    if out.returncode != 0:
        msg = f"cannot read the Go environment: {out.stderr.strip()}"
        raise CheckError(msg)
    return {k: v for k, v in json.loads(out.stdout).items() if k in FETCH_SETTINGS}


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


def replace_problems(root: Path, module: str, mod: dict, graph: set[str] | None) -> list[str]:
    """First-party requirements need replaces; first-party replaces must point home.

    graph is the module graph (go list -m all), or None when it could not be
    listed (tidy then reports why).
    """
    problems = []
    replaced = {}
    for r in mod.get("Replace") or []:
        old, new = r["Old"]["Path"], r["New"]
        if not old.startswith(FIRST_PARTY + "/"):
            continue
        replaced[old] = new
        if graph is not None and old not in graph:
            problems.append(f"replaces {old}, which is not in the module graph (a stale replace)")
            continue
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


def build_problems(where: Path, env: dict[str, str]) -> list[str]:
    """Standalone go build and go vet; vet is not run when the build fails.

    The build's output goes to the null device: where ./... is a single main
    package, go build would otherwise write its binary into the module.
    """
    vet = ["vet", "-mod=readonly", "./..."]
    for args in (["build", "-mod=readonly", "-o", os.devnull, "./..."], vet):
        out = go(args, where, env)
        if out.returncode != 0:
            detail = "\n".join(s for s in (out.stdout.strip(), out.stderr.strip()) if s)
            problem = f"GOWORK=off go {' '.join(args)} failed:\n{detail}"
            if args[0] == "build":
                return [problem, f"GOWORK=off go {' '.join(vet)} not run: the build failed"]
            return [problem]
    return []


def check_module(root: Path, module: str, env: dict[str, str], build: bool = False) -> Result:
    """Every per-module check, collecting all problems rather than stopping at one."""
    result = Result(module)
    if module == ".":
        result.problems.append(
            "a go.mod at the repository root: every Go module here has its own directory"
        )
        return result
    where = root / module
    parsed = go(["mod", "edit", "-json"], where, env)
    if parsed.returncode != 0:
        result.problems.append(f"go.mod does not parse: {parsed.stderr.strip()}")
        return result
    mod = json.loads(parsed.stdout)
    path = (mod.get("Module") or {}).get("Path", "")
    if path != f"{FIRST_PARTY}/{module}":
        result.problems.append(f"declares module {path!r}; want {FIRST_PARTY}/{module}")
    listed = go(["list", "-m", "all"], where, env)
    graph = (
        {line.split()[0] for line in listed.stdout.splitlines() if line.strip()}
        if listed.returncode == 0
        else None
    )
    result.problems.extend(replace_problems(root, module, mod, graph))
    tidy = go(["mod", "tidy", "-diff"], where, env)
    if tidy.returncode != 0:
        detail = "\n".join(s for s in (tidy.stdout.strip(), tidy.stderr.strip()) if s)
        result.problems.append(
            "GOWORK=off go mod tidy -diff failed: the module does not resolve on its own, "
            "or go.mod/go.sum differ from what tidy writes (run it there without -diff):\n" + detail
        )
    if build:
        result.problems.extend(build_problems(where, env))
    return result


def inventory(
    root: Path, env: dict[str, str], outside: dict[str, str]
) -> tuple[list[str], list[Result]]:
    """Every module in the tree, and the accounting problems (steps 1 and 2)."""
    modules = discover(root)
    if not modules:
        msg = f"no go.mod found under {root}"
        raise CheckError(msg)
    accounting = coverage_problems(
        modules,
        workspace_uses(root, env),
        outside,
        lambda m: (root / m / "go.mod").is_file(),
    )
    return modules, accounting


def check(
    root: Path,
    jobs: int,
    base_env: dict[str, str],
    outside: dict[str, str] | None = None,
    *,
    build: bool = False,
) -> tuple[list[str], list[Result]]:
    """The modules found, and every result: failures first, each in a stable order."""
    require_go(root, dict(base_env, GOWORK="off"))
    env = standalone_env(base_env, fetch_settings(root, dict(base_env, GOWORK="off")))
    exceptions = OUTSIDE_WORKSPACE if outside is None else outside
    modules, results = inventory(root, env, exceptions)
    with ThreadPoolExecutor(max_workers=max(1, jobs)) as pool:
        results += pool.map(lambda m: check_module(root, m, env, build), modules)
    return modules, [r for r in results if r.problems] + [r for r in results if not r.problems]


def accounted_modules(
    root: Path, base_env: dict[str, str], outside: dict[str, str] | None = None
) -> list[str]:
    """Every module, once each is accounted for; CheckError naming the cause if not."""
    require_go(root, dict(base_env, GOWORK="off"))
    exceptions = OUTSIDE_WORKSPACE if outside is None else outside
    modules, accounting = inventory(root, dict(base_env, GOWORK="off"), exceptions)
    if accounting:
        lines = [f"{r.module}: {p}" for r in accounting for p in r.problems]
        msg = "the Go modules are not all accounted for:\n  " + "\n  ".join(lines)
        raise CheckError(msg)
    if any(m == "." or any(c.isspace() for c in m) for m in modules):
        msg = f"a module directory is the root or contains whitespace: {modules}"
        raise CheckError(msg)
    return modules


def run_each(  # noqa: PLR0913 - each argument is an independent knob
    root: Path,
    command: list[str],
    base_env: dict[str, str],
    outside: dict[str, str] | None = None,
    out: TextIO = sys.stdout,
    err: TextIO = sys.stderr,
) -> int:
    """Run command in every module, stopping at the first failure; its exit status."""
    if not command:
        err.write("check_go_modules: --each needs a command\n")
        return 2
    exceptions = OUTSIDE_WORKSPACE if outside is None else outside
    modules = accounted_modules(root, base_env, exceptions)
    # Resolved once, as a shell would: on Windows that applies PATHEXT, so a
    # .cmd or .bat tool (an npm shim, say) is found, which a bare name given to
    # subprocess is not.
    program = shutil.which(command[0], path=base_env.get("PATH"))
    if program is None:
        err.write(f"check_go_modules: {command[0]} is not on PATH; nothing was run\n")
        return 127
    shown = " ".join(command)
    for m in modules:
        env = dict(base_env, GOWORK="off") if m in exceptions else dict(base_env)
        mode = " (outside go.work: GOWORK=off)" if m in exceptions else ""
        out.write(f"== {m}{mode}\n")
        out.flush()
        done = subprocess.run([program, *command[1:]], cwd=root / m, env=env, check=False)  # noqa: S603 - the caller's own command
        if done.returncode != 0:
            err.write(f"FAIL {m}: {shown} exited {done.returncode}\n")
            return done.returncode
    out.write(f"{shown}: passed in all {len(modules)} modules\n")
    return 0


def annotation(text: str) -> str:
    """Escape a GitHub Actions workflow-command message."""
    return text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def annotation_property(text: str) -> str:
    """Escape a workflow-command property value (file=, title=)."""
    return annotation(text).replace(":", "%3A").replace(",", "%2C")


def parse_args(argv: list[str]) -> tuple[argparse.Namespace, list[str] | None]:
    """The options, and the --each command (everything after it, verbatim) or None.

    argparse cannot take a command that itself contains "--", so the command
    is split off by hand before the options are parsed.
    """
    each = None
    if "--each" in argv:
        i = argv.index("--each")
        argv, each = argv[:i], argv[i + 1 :]
    parser = argparse.ArgumentParser(
        description=__doc__.split("\n\n")[0],
        epilog="--each COMMAND...: run COMMAND in every module; it must come last.",
    )
    parser.add_argument("root", nargs="?", default=".", type=Path)
    parser.add_argument("--jobs", type=int, default=min(4, os.cpu_count() or 1))
    parser.add_argument(
        "--build", action="store_true", help="also go build and go vet every module standalone"
    )
    parser.add_argument("--list", action="store_true", help="print every module, one per line")
    args = parser.parse_args(argv)
    if args.list and each is not None:
        parser.error("--list and --each are alternatives")
    jobs_given = any(a == "--jobs" or a.startswith("--jobs=") for a in argv)
    if (args.list or each is not None) and (args.build or jobs_given):
        parser.error("--build and --jobs apply to the check, not to --list or --each")
    return args, each


def main(argv: list[str] | None = None) -> int:
    """Check every module; print each failure with the module it belongs to."""
    args, each = parse_args(list(sys.argv[1:] if argv is None else argv))
    root = args.root.resolve()
    try:
        if args.list:
            sys.stdout.write("".join(f"{m}\n" for m in accounted_modules(root, dict(os.environ))))
            return 0
        if each is not None:
            return run_each(root, each, dict(os.environ))
        modules, results = check(root, args.jobs, dict(os.environ), build=args.build)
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
                where = annotation_property(f"{r.module}/go.mod")
                sys.stdout.write(f"::error file={where},title=Go module independence::{first}\n")
    failing = {r.module for r in failed}
    checks = "tidy, build and vet" if args.build else "tidy"
    sys.stdout.write(
        f"{len(modules)} modules checked standalone (GOWORK=off; {checks}): "
        f"{len(set(modules) - failing)} passed; problems in {len(failing)} "
        f"(modules or go.work entries)\n"
    )
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
