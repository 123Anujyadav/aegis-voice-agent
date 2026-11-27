"""Tests of how the repository uses check_go_modules: the Taskfile and pr-go.

Standard library only, like the other tools/ci tests: they read the files as
text (the gate job has no YAML library) and reuse ci_gate's own trigger
parser. The tests that need Go or Task skip without them; pr-go sets
GO_MODULE_CHECK_REQUIRE_GO=1, under which the Go ones cannot skip. Task is
not installed in CI, so its test runs locally only.
"""

from __future__ import annotations

import os
from pathlib import Path
import re
import shutil
import subprocess
import unittest

import check_go_modules as cgm
import ci_gate

ROOT = Path(__file__).resolve().parents[2]
TASKFILE = (ROOT / "Taskfile.yml").read_text(encoding="utf-8")
WORKFLOWS = ROOT / ".github" / "workflows"
PR_GO = (WORKFLOWS / "pr-go.yml").read_text(encoding="utf-8")
REQUIRE_GO = os.environ.get("GO_MODULE_CHECK_REQUIRE_GO") == "1"


def go_usable() -> bool:
    """A Go new enough for the module check is on PATH."""
    try:
        cgm.require_go(ROOT, dict(os.environ, GOWORK="off"))
    except cgm.CheckError:
        return False
    return True


GO = go_usable()


def go_task() -> str | None:
    """The path of go-task, if that is what `task` on PATH is (not Taskwarrior)."""
    task = shutil.which("task")
    if task is None:
        return None
    try:
        out = subprocess.run(  # noqa: S603 - the task on PATH, fixed arguments
            [task, "--help"],
            capture_output=True,
            stdin=subprocess.DEVNULL,
            text=True,
            timeout=30,
            check=False,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    return task if "Usage: task [flags...] [task...]" in out.stdout + out.stderr else None


GO_TASK = go_task()


def block(text: str, header: str) -> str:
    """The lines of a YAML mapping entry: its header and everything indented below it."""
    lines = text.splitlines()
    start = lines.index(header)
    indent = len(header) - len(header.lstrip())
    body = [header]
    for line in lines[start + 1 :]:
        if line.strip() and len(line) - len(line.lstrip()) <= indent:
            break
        body.append(line)
    return "\n".join(body)


class TaskfileTest(unittest.TestCase):
    """Every Go task runs in every module, from the one module list."""

    def test_there_is_no_hand_kept_module_list(self) -> None:
        # The old GO_MODULES list (11 of 53) put a module path on each line.
        # Neither that form nor an inline [ ... ] list of modules may return.
        # A command that names a path (contracts:drift's git diff) is not a list.
        code = [ln for ln in TASKFILE.splitlines() if not ln.lstrip().startswith("#")]
        one_per_line = re.compile(r"\s*(?:-\s*)?['\"]?(?:packages|services)/go/[\w./-]+['\"]?,?\s*")
        inline = re.compile(r"\[[^\]]*(?:packages|services)/go/\w")
        listed = [ln for ln in code if one_per_line.fullmatch(ln) or inline.search(ln)]
        self.assertEqual(listed, [])
        self.assertNotRegex(TASKFILE, r"(?m)^\s+GO_MODULES:")

    def test_every_go_task_goes_through_the_module_list(self) -> None:
        self.assertRegex(
            TASKFILE,
            r"(?m)^  GO_EACH: '.*tools/ci/check_go_modules\.py\" \"\{\{\.ROOT\}\}\" --each'$",
        )
        self.assertIn("'{{.GO_EACH}} go {{.GOCMD}}'", block(TASKFILE, "  go:foreach:"))
        self.assertIn("'{{.GO_EACH}} golangci-lint run ./...'", block(TASKFILE, "  go:lint:"))
        for task in ("go:build", "go:test", "go:test:short", "go:vet", "go:tidy"):
            self.assertIn("task: go:foreach", block(TASKFILE, f"  {task}:"), task)
        # The installed govulncheck: no go.mod requires x/vuln, so `go run` of it fails.
        self.assertIn("'{{.GO_EACH}} govulncheck ./...'", block(TASKFILE, "  go:vuln:"))
        self.assertIn("--list", block(TASKFILE, "  go:modules:"))
        # No binary is written into a module directory.
        self.assertIn("build -o {{if eq OS", block(TASKFILE, "  go:build:"))
        self.assertIn("--build", block(TASKFILE, "  go:mod:check:"))
        # No Go task iterates a variable any more (Terraform's TF_ENVS is not ours).
        loops = re.findall(r"for: \{ var: (\w+)", TASKFILE)
        self.assertEqual([v for v in loops if v != "TF_ENVS"], [])

    @unittest.skipUnless(GO or REQUIRE_GO, "needs Go 1.23 or later on PATH")
    def test_the_list_is_every_module_including_the_exception(self) -> None:
        modules = cgm.accounted_modules(ROOT, dict(os.environ))
        self.assertEqual(modules, cgm.discover(ROOT))
        self.assertGreater(len(modules), 11, "fell back to the old hand-kept list")
        for exception in cgm.OUTSIDE_WORKSPACE:
            self.assertIn(exception, modules)

    @unittest.skipUnless(GO_TASK, "Task (go-task) is not installed (it is not in CI)")
    def test_task_go_modules_prints_the_same_list(self) -> None:
        out = subprocess.run(  # noqa: S603 - go-task on PATH, fixed arguments
            [GO_TASK, "-d", str(ROOT), "go:modules"],
            capture_output=True,
            stdin=subprocess.DEVNULL,
            text=True,
            check=True,
        )
        self.assertEqual(out.stdout.split(), cgm.accounted_modules(ROOT, dict(os.environ)))


class PrGoWorkflowTest(unittest.TestCase):
    """The module-independence job, as actionlint is not available offline."""

    job = block(PR_GO, "  module-independence:")

    def test_the_job_runs_every_check_and_nothing_can_skip_or_soften_it(self) -> None:
        self.assertIn("name: Go modules resolve standalone", self.job)
        self.assertIn("run: python3 -I tools/ci/check_go_modules.py . --build", self.job)
        self.assertIn(
            "run: python3 -I -m unittest discover -s tools/ci -p 'check_go_*_test.py' -v", self.job
        )
        self.assertIn('GO_MODULE_CHECK_REQUIRE_GO: "1"', self.job)
        for soft in ("continue-on-error", "if:", "needs:", "|| true", "set +e"):
            self.assertNotIn(soft, self.job)
        # Each run is one command, so its exit status is the step's.
        for run in re.findall(r"(?m)^\s+run: (.*)$", self.job):
            self.assertNotRegex(run, r"[|;&]", run)

    def test_the_cache_covers_every_module(self) -> None:
        self.assertIn('cache-dependency-path: "**/go.sum"', self.job)
        self.assertIn("go-version: ${{ env.GO_VERSION }}", self.job)
        minutes = int(re.search(r"timeout-minutes: (\d+)", self.job)[1])
        self.assertGreaterEqual(minutes, 30)

    def test_its_actions_are_pinned_like_the_rest_of_the_file(self) -> None:
        uses = re.findall(r"uses: (\S+)", self.job)
        self.assertEqual(len(uses), 2)
        for u in uses:
            self.assertRegex(u, r"@[0-9a-f]{40}$")
            self.assertGreater(PR_GO.count(u), 1, f"{u} differs from the other jobs' pin")

    def test_the_go_version_is_the_same_everywhere_and_new_enough(self) -> None:
        versions = {
            p.name: m[1]
            for p in sorted(WORKFLOWS.glob("*.yml"))
            if (m := re.search(r'(?m)^  GO_VERSION: "(\d+\.\d+\.\d+)"', p.read_text("utf-8")))
        }
        self.assertIn("pr-go.yml", versions)
        self.assertEqual(len(set(versions.values())), 1, versions)
        ci = tuple(int(x) for x in versions["pr-go.yml"].split("."))
        for module in cgm.discover(ROOT):
            text = (ROOT / module / "go.mod").read_text(encoding="utf-8")
            directive = re.search(r"(?m)^go (\d+)\.(\d+)(?:\.(\d+))?$", text)
            want = tuple(int(x or 0) for x in directive.groups())
            self.assertLessEqual(want, ci, f"{module} needs go {want}; CI has {ci}")
            self.assertNotRegex(text, r"(?m)^toolchain ", f"{module}: GOTOOLCHAIN=local in CI")

    def test_expressions_name_only_known_contexts(self) -> None:
        contexts = {"env", "matrix", "needs", "steps", "strategy", "github", "runner", "job"}
        contexts |= {"secrets", "inputs", "vars"}
        functions = {"fromJSON", "toJSON", "hashFiles", "format", "contains", "join"}
        status = {"success", "failure", "cancelled", "always"}
        known = contexts | functions | status
        exprs = re.findall(r"\$\{\{(.*?)\}\}", PR_GO)
        self.assertEqual(PR_GO.count("${{"), len(exprs), "an expression is not closed")
        for e in exprs:
            first = re.match(r"\s*!?\s*([A-Za-z]+)", e)
            self.assertIsNotNone(first, f"expression without a context or function: {e}")
            self.assertIn(first[1], known, e)

    def test_ci_gate_starts_pr_go_for_the_check_its_tests_and_any_go_mod(self) -> None:
        for changed in (
            "tools/ci/check_go_modules.py",
            "tools/ci/check_go_modules_test.py",
            "tools/ci/check_go_ci_config_test.py",
            "packages/go/speechproviders/google/go.mod",
            "go.work",
        ):
            got = ci_gate.expected_workflows(WORKFLOWS, "main", [changed])
            self.assertIn(".github/workflows/pr-go.yml", got, changed)

    def test_ci_gate_does_not_treat_the_job_as_advisory(self) -> None:
        name = re.search(r"(?m)^    name: (.*)$", self.job)[1]
        self.assertIsNone(re.match(ci_gate.ADVISORY_JOB, name))


if __name__ == "__main__":
    unittest.main()
