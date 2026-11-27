"""Tests for check_go_modules (standard library only, no network).

The tests that run the go command build throwaway module trees with no
external dependency, and run with GOPROXY=off and GOTOOLCHAIN=local. Without
a Go of 1.23 or later on PATH they skip, unless GO_MODULE_CHECK_REQUIRE_GO=1,
which pr-go sets so that they can never skip there.
"""

from __future__ import annotations

import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import check_go_modules as cgm

FP = cgm.FIRST_PARTY


def go_usable() -> bool:
    """A Go new enough for go mod tidy -diff is on PATH."""
    try:
        cgm.require_go(Path.cwd(), dict(os.environ, GOTOOLCHAIN="local"))
    except cgm.CheckError:
        return False
    return True


GO = go_usable()
REQUIRE_GO = os.environ.get("GO_MODULE_CHECK_REQUIRE_GO") == "1"


def write(path: Path, text: str) -> None:
    """Write a file, creating its directories."""
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


class DiscoverTest(unittest.TestCase):
    """Finding every go.mod in a tree."""

    def test_finds_nested_modules_and_skips_what_go_skips(self) -> None:
        root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, root, True)
        for d in [
            "packages/go/a",
            "packages/go/a/nested",
            "services/go/b",
            ".claude/worktrees/x/packages/go/a",
            "packages/go/a/testdata/fixture",
            "vendor/example.com/m",
            "web/node_modules/m",
        ]:
            write(root / d / "go.mod", "module x\n")
        self.assertEqual(
            cgm.discover(root), ["packages/go/a", "packages/go/a/nested", "services/go/b"]
        )


class CoverageTest(unittest.TestCase):
    """Every module is in go.work or a listed exception, and no more."""

    def test_clean(self) -> None:
        self.assertEqual(cgm.coverage_problems(["a", "b"], ["a"], {"b": "reason"}), [])

    def test_a_new_module_missing_from_go_work_is_reported(self) -> None:
        got = cgm.coverage_problems(["a", "new"], ["a"], {})
        self.assertEqual([r.module for r in got], ["new"])
        self.assertIn("not in go.work", got[0].problems[0])

    def test_a_go_work_entry_without_go_mod_is_reported(self) -> None:
        got = cgm.coverage_problems(["a"], ["a", "gone"], {})
        self.assertEqual([r.module for r in got], ["gone"])
        self.assertIn("has no go.mod", got[0].problems[0])

    def test_stale_and_contradictory_exceptions_are_reported(self) -> None:
        got = cgm.coverage_problems(["a"], ["a"], {"a": "r", "gone": "r"})
        self.assertEqual([r.module for r in got], ["a", "gone"])
        self.assertIn("go.work uses it", got[0].problems[0])
        self.assertIn("stale", got[1].problems[0])

    def test_every_exception_names_its_reason(self) -> None:
        for module, reason in cgm.OUTSIDE_WORKSPACE.items():
            self.assertTrue(reason.strip(), module)


class EnvironmentTest(unittest.TestCase):
    """The workspace is off and first-party paths are never fetched, whatever the caller set."""

    def test_overrides_the_callers_workspace_and_keeps_their_settings(self) -> None:
        env = cgm.standalone_env(
            {"GOWORK": "/repo/go.work", "GOPRIVATE": "corp.example", "GOVCS": "*:git"}
        )
        self.assertEqual(env["GOWORK"], "off")
        self.assertEqual(env["GOPRIVATE"], f"{FP},corp.example")
        self.assertEqual(env["GOVCS"], f"{FP}:off,*:git")

    def test_annotations_cannot_break_out_of_one_line(self) -> None:
        self.assertEqual(cgm.annotation("a%b\nc\rd"), "a%25b%0Ac%0Dd")


@unittest.skipUnless(GO or REQUIRE_GO, "needs Go 1.23 or later on PATH")
class GoCheckTest(unittest.TestCase):
    """The whole check over small module trees, with the real go command."""

    def setUp(self) -> None:
        if REQUIRE_GO and not GO:
            self.fail("GO_MODULE_CHECK_REQUIRE_GO=1, but no Go 1.23 or later is on PATH")
        self.root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.root, True)
        self.env = dict(
            os.environ,
            GOPROXY="off",
            GOTOOLCHAIN="local",
            GOFLAGS="-mod=readonly",
            GOCACHE=str(self.root / ".cache" / "build"),
        )
        self.env.pop("GOWORK", None)
        # Two modules: b, and a which imports it.
        self.module("packages/go/b", "", "package b\n\n// B is b.\nconst B = 1\n")
        self.module(
            "packages/go/a",
            f"require {FP}/packages/go/b v0.0.0\n\nreplace {FP}/packages/go/b => ../b\n",
            f'package a\n\nimport "{FP}/packages/go/b"\n\n// A is a.\nconst A = b.B\n',
        )
        self.work(["packages/go/a", "packages/go/b"])

    def module(self, rel: str, extra: str, source: str) -> None:
        write(self.root / rel / "go.mod", f"module {FP}/{rel}\n\ngo 1.21\n\n{extra}")
        write(self.root / rel / "x.go", source)

    def work(self, uses: list[str]) -> None:
        lines = "\n".join(f"\t./{u}" for u in uses)
        write(self.root / "go.work", f"go 1.21\n\nuse (\n{lines}\n)\n")

    def run_check(self) -> dict[str, list[str]]:
        _, results = cgm.check(self.root, 2, self.env, {})
        return {r.module: r.problems for r in results if r.problems}

    def test_a_clean_tree_passes(self) -> None:
        self.assertEqual(self.run_check(), {})

    def test_the_command_line_reports_and_fails(self) -> None:
        write(self.root / "packages/go/a/go.mod", "module\n")
        out = subprocess.run(  # noqa: S603 - this repository's own script
            [sys.executable, "-I", str(Path(cgm.__file__)), str(self.root)],
            env=dict(self.env, GITHUB_ACTIONS="true"),
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(out.returncode, 1, out.stdout + out.stderr)
        self.assertIn("FAIL packages/go/a: go.mod does not parse", out.stdout)
        # In GitHub Actions, also an annotation on that module's go.mod, on one line.
        self.assertIn(
            "::error file=packages/go/a/go.mod,title=Go module independence::go.mod does not parse",
            out.stdout,
        )

    def test_a_stale_requirement_fails_tidy(self) -> None:
        # b gains a requirement on a, which it never imports.
        self.module(
            "packages/go/b",
            f"require {FP}/packages/go/a v0.0.0\n\nreplace {FP}/packages/go/a => ../a\n",
            "package b\n\n// B is b.\nconst B = 1\n",
        )
        got = self.run_check()
        self.assertEqual(list(got), ["packages/go/b"])
        self.assertIn("tidy -diff failed", got["packages/go/b"][0])

    def test_a_missing_requirement_fails_tidy(self) -> None:
        self.module(
            "packages/go/a",
            f"replace {FP}/packages/go/b => ../b\n",
            f'package a\n\nimport "{FP}/packages/go/b"\n\n// A is a.\nconst A = b.B\n',
        )
        got = self.run_check()
        self.assertEqual(list(got), ["packages/go/a"])
        self.assertIn("tidy -diff failed", got["packages/go/a"][-1])

    def test_workspace_only_resolution_does_not_pass(self) -> None:
        # a requires b with no replace: the workspace resolves it, alone it cannot.
        self.module(
            "packages/go/a",
            f"require {FP}/packages/go/b v0.0.0\n",
            f'package a\n\nimport "{FP}/packages/go/b"\n\n// A is a.\nconst A = b.B\n',
        )
        in_workspace = subprocess.run(  # noqa: S603 - fixed arguments
            ["go", "build", "./..."],  # noqa: S607 - the go on PATH
            cwd=self.root / "packages/go/a",
            env=dict(self.env, GOWORK=str(self.root / "go.work")),
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(in_workspace.returncode, 0, "the workspace build is the false pass")
        # Even with the caller's GOWORK naming the workspace, the check turns it off.
        self.env["GOWORK"] = str(self.root / "go.work")
        got = self.run_check()
        self.assertEqual(list(got), ["packages/go/a"])
        problems = "\n".join(got["packages/go/a"])
        self.assertIn("without a replace", problems)
        self.assertIn("tidy -diff failed", problems)

    def test_a_replace_pointing_at_the_wrong_module_is_reported(self) -> None:
        self.module("packages/go/c", "", "package c\n")
        self.work(["packages/go/a", "packages/go/b", "packages/go/c"])
        text = (self.root / "packages/go/a/go.mod").read_text(encoding="utf-8")
        write(self.root / "packages/go/a/go.mod", text.replace("=> ../b", "=> ../c"))
        got = self.run_check()
        self.assertIn(f"which holds {FP}/packages/go/c", "\n".join(got["packages/go/a"]))

    def test_a_module_path_that_does_not_match_its_directory_is_reported(self) -> None:
        write(self.root / "packages/go/b/go.mod", f"module {FP}/packages/go/other\n\ngo 1.21\n")
        got = self.run_check()
        self.assertIn("declares module", got["packages/go/b"][0])

    def test_a_malformed_go_mod_is_reported_by_module(self) -> None:
        write(self.root / "packages/go/b/go.mod", "module\n\ngo one.two\n")
        got = self.run_check()
        self.assertIn("packages/go/b", got)
        self.assertIn("go.mod does not parse", got["packages/go/b"][0])

    def test_a_new_module_outside_go_work_is_reported(self) -> None:
        self.module("services/go/new", "", "package new\n")
        got = self.run_check()
        self.assertEqual(list(got), ["services/go/new"])
        self.assertIn("not in go.work", got["services/go/new"][0])

    def test_a_go_work_entry_without_go_mod_is_reported(self) -> None:
        self.work(["packages/go/a", "packages/go/b", "packages/go/gone"])
        got = self.run_check()
        self.assertEqual(list(got), ["packages/go/gone"])
        self.assertIn("has no go.mod", got["packages/go/gone"][0])

    def test_no_go_work_is_an_error_not_a_pass(self) -> None:
        (self.root / "go.work").unlink()
        with self.assertRaises(cgm.CheckError):
            cgm.check(self.root, 1, self.env, {})

    def test_the_check_never_writes_go_mod(self) -> None:
        path = self.root / "packages/go/b/go.mod"
        stale = f"module {FP}/packages/go/b\n\ngo 1.21\n\nrequire example.com/unused v1.0.0\n"
        write(path, stale)
        self.run_check()
        self.assertEqual(path.read_text(encoding="utf-8"), stale)


if __name__ == "__main__":
    unittest.main()
