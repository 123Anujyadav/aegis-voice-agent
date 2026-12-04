"""Tests for check_go_modules (standard library only, no network).

The tests that run the go command build throwaway module trees with no
external dependency, and run with GOPROXY=off and GOTOOLCHAIN=local. Without
a Go of 1.23 or later on PATH they skip, unless GO_MODULE_CHECK_REQUIRE_GO=1,
which pr-go sets so that they can never skip there.
"""

from __future__ import annotations

import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import check_go_modules as cgm

# A child command that records, in its module directory, the GOWORK it saw.
RECORD_GOWORK = "import os; open('gowork.seen', 'w').write(os.environ.get('GOWORK', '<unset>'))"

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
    path.write_text(text, encoding="utf-8", newline="\n")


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

    def test_a_directory_it_cannot_read_stops_the_check(self) -> None:
        with self.assertRaises(cgm.CheckError):
            cgm.discover(Path(tempfile.mkdtemp()) / "missing")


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

    def test_a_go_work_entry_under_a_skipped_directory_says_so(self) -> None:
        got = cgm.coverage_problems(["a"], ["a", ".tools/m"], {}, lambda m: m == ".tools/m")
        self.assertIn("cannot discover its go.mod", got[0].problems[0])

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

    def test_ours_go_first_in_every_fetch_setting_go_reports(self) -> None:
        # What go env reports wins over the process environment: it includes a
        # go env file, and GONOPROXY's default from GOPRIVATE.
        env = cgm.standalone_env(
            {"GONOPROXY": "stale.example"},
            {
                "GOPRIVATE": "corp.example",
                "GONOPROXY": "corp.example",
                "GONOSUMDB": "corp.example",
                "GOVCS": "",
            },
        )
        for key in ("GOPRIVATE", "GONOPROXY", "GONOSUMDB"):
            self.assertEqual(env[key], f"{FP},corp.example", key)
        self.assertEqual(env["GOVCS"], f"{FP}:off")

    def test_annotations_cannot_break_out_of_one_line(self) -> None:
        self.assertEqual(cgm.annotation("a%b\nc\rd"), "a%25b%0Ac%0Dd")
        self.assertEqual(cgm.annotation_property("a:b,c"), "a%3Ab%2Cc")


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
            # Its own module cache: the trees need no external module, and the
            # results must not depend on the state of the shared one.
            GOMODCACHE=str(self.root / ".cache" / "mod"),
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

    def run_check(
        self, outside: dict[str, str] | None = None, *, build: bool = False
    ) -> dict[str, list[str]]:
        _, results = cgm.check(self.root, 2, self.env, outside or {}, build=build)
        got: dict[str, list[str]] = {}
        for r in results:
            if r.problems:
                got.setdefault(r.module, []).extend(r.problems)
        return got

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
        # Refused by our GOVCS rule, not merely by GOPROXY=off.
        self.assertIn("GOVCS disallows", problems)
        # Nor does it build standalone.
        built = "\n".join(self.run_check(build=True)["packages/go/a"])
        self.assertIn("GOWORK=off go build -mod=readonly -o", built)

    def test_a_replace_pointing_at_the_wrong_module_is_reported(self) -> None:
        self.module("packages/go/c", "", "package c\n")
        self.work(["packages/go/a", "packages/go/b", "packages/go/c"])
        text = (self.root / "packages/go/a/go.mod").read_text(encoding="utf-8")
        write(self.root / "packages/go/a/go.mod", text.replace("=> ../b", "=> ../c"))
        got = self.run_check()
        self.assertIn(f"which holds {FP}/packages/go/c", "\n".join(got["packages/go/a"]))

    def test_a_stale_replace_is_reported(self) -> None:
        # Tidy keeps a replace for a module nothing requires; the check does not.
        self.module("packages/go/c", "", "package c\n")
        self.work(["packages/go/a", "packages/go/b", "packages/go/c"])
        path = self.root / "packages/go/b/go.mod"
        write(path, path.read_text(encoding="utf-8") + f"\nreplace {FP}/packages/go/c => ../c\n")
        got = self.run_check()
        self.assertEqual(list(got), ["packages/go/b"])
        self.assertIn("not in the module graph", got["packages/go/b"][0])

    def test_a_module_outside_go_work_is_still_checked(self) -> None:
        # The exception accounts for its absence from go.work; it is still tidied.
        self.module(
            "packages/go/outside",
            "require example.com/unused v1.0.0\n",
            "package outside\n",
        )
        got = self.run_check({"packages/go/outside": "a test exception"})
        self.assertEqual(list(got), ["packages/go/outside"])
        self.assertIn("tidy -diff failed", got["packages/go/outside"][0])
        self.module("packages/go/outside", "", "package outside\n")
        self.assertEqual(self.run_check({"packages/go/outside": "a test exception"}), {})

    def test_a_go_mod_at_the_root_is_reported(self) -> None:
        write(self.root / "go.mod", f"module {FP}\n\ngo 1.21\n")
        got = self.run_check()
        self.assertIn("repository root", "\n".join(got["."]))

    def test_a_go_work_entry_under_a_hidden_directory_is_reported(self) -> None:
        self.module(".tools/m", "", "package m\n")
        self.work(["packages/go/a", "packages/go/b", ".tools/m"])
        got = self.run_check()
        self.assertEqual(list(got), [".tools/m"])
        self.assertIn("cannot discover its go.mod", got[".tools/m"][0])

    def test_a_go_env_file_setting_is_kept_behind_ours(self) -> None:
        goenv = self.root / ".config" / "go.env"
        write(goenv, "GONOPROXY=corp.example\n")
        settings = cgm.fetch_settings(self.root, dict(self.env, GOENV=str(goenv)))
        self.assertEqual(settings["GONOPROXY"], "corp.example")
        env = cgm.standalone_env(self.env, settings)
        self.assertEqual(env["GONOPROXY"], f"{FP},corp.example")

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
        self.run_check(build=True)
        self.assertEqual(path.read_text(encoding="utf-8"), stale)

    # -- standalone build and vet (VA-10.4) ---------------------------------

    def test_a_clean_tree_builds_and_vets(self) -> None:
        self.assertEqual(self.run_check(build=True), {})

    def test_the_build_leaves_no_binary_behind(self) -> None:
        # ./... is one main package: a plain go build would write its binary here.
        self.module("services/go/svc", "", "package main\n\nfunc main() {}\n")
        self.work(["packages/go/a", "packages/go/b", "services/go/svc"])
        before = sorted(p.name for p in (self.root / "services/go/svc").iterdir())
        self.assertEqual(self.run_check(build=True), {})
        after = sorted(p.name for p in (self.root / "services/go/svc").iterdir())
        self.assertEqual(after, before)

    def test_a_build_failure_names_its_module(self) -> None:
        # Tidy cannot see it: tidy does not type-check.
        write(self.root / "packages/go/b/broken.go", "package b\n\nvar _ = undefined\n")
        self.assertEqual(self.run_check(), {})
        got = self.run_check(build=True)
        # b, and a, which imports it; a's failure points at b's file.
        self.assertEqual(sorted(got), ["packages/go/a", "packages/go/b"])
        self.assertIn("GOWORK=off go build -mod=readonly -o", got["packages/go/b"][0])
        self.assertIn("undefined", got["packages/go/b"][0])
        self.assertIn(
            "GOWORK=off go vet -mod=readonly ./... not run: the build failed",
            got["packages/go/b"][1],
        )
        self.assertIn("broken.go", got["packages/go/a"][0])

    def test_a_vet_failure_names_its_module(self) -> None:
        # It builds, but vet's printf check fails; and only a test file has it.
        write(
            self.root / "packages/go/b/b_test.go",
            'package b\n\nimport (\n\t"fmt"\n\t"testing"\n)\n\n'
            'func TestB(t *testing.T) { _ = fmt.Sprintf("%d", "x") }\n',
        )
        got = self.run_check(build=True)
        self.assertEqual(list(got), ["packages/go/b"])
        self.assertEqual(len(got["packages/go/b"]), 1)
        self.assertIn("GOWORK=off go vet -mod=readonly ./... failed", got["packages/go/b"][0])
        self.assertIn("b_test.go", got["packages/go/b"][0])

    def test_the_command_line_fails_on_a_vet_failure(self) -> None:
        write(
            self.root / "packages/go/a/bad.go",
            'package a\n\nimport "fmt"\n\n// F is f.\nfunc F() string { return fmt.Sprintf("%d", "x") }\n',
        )
        out = self.cli("--build")
        self.assertEqual(out.returncode, 1, out.stdout + out.stderr)
        self.assertIn(
            "FAIL packages/go/a: GOWORK=off go vet -mod=readonly ./... failed", out.stdout
        )

    # -- the module list and running a command in every module ---------------

    def cli(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run(  # noqa: S603 - this repository's own script
            [sys.executable, "-I", str(Path(cgm.__file__)), str(self.root), *args],
            env=self.env,
            capture_output=True,
            text=True,
            check=False,
        )

    def test_the_list_includes_a_new_module_and_an_exception(self) -> None:
        self.module("services/go/new", "", "package new\n")
        self.module("packages/go/outside", "", "package outside\n")
        self.work(["packages/go/a", "packages/go/b", "services/go/new"])
        got = cgm.accounted_modules(
            self.root, self.env, {"packages/go/outside": "a test exception"}
        )
        self.assertEqual(
            got, ["packages/go/a", "packages/go/b", "packages/go/outside", "services/go/new"]
        )

    def test_the_list_refuses_a_module_nobody_accounted_for(self) -> None:
        self.module("services/go/new", "", "package new\n")
        with self.assertRaises(cgm.CheckError) as e:
            cgm.accounted_modules(self.root, self.env, {})
        self.assertIn("services/go/new: has a go.mod but is not in go.work", str(e.exception))
        out = self.cli("--list")
        self.assertEqual(out.returncode, 2)
        self.assertEqual(out.stdout, "")
        self.assertIn("services/go/new", out.stderr)

    def test_each_uses_the_workspace_except_for_an_exception(self) -> None:
        self.module("packages/go/outside", "", "package outside\n")
        env = dict(self.env, GOWORK=str(self.root / "go.work"))
        status = cgm.run_each(
            self.root,
            [sys.executable, "-c", RECORD_GOWORK],
            env,
            {"packages/go/outside": "a test exception"},
            out=io.StringIO(),
        )
        self.assertEqual(status, 0)
        seen = {
            m: (self.root / m / "gowork.seen").read_text(encoding="utf-8")
            for m in ("packages/go/a", "packages/go/b", "packages/go/outside")
        }
        self.assertEqual(seen["packages/go/outside"], "off")
        self.assertEqual(seen["packages/go/a"], str(self.root / "go.work"))
        self.assertEqual(seen["packages/go/b"], str(self.root / "go.work"))

    def test_each_stops_at_the_first_failure_and_names_its_module(self) -> None:
        self.module("packages/go/c", "", "package c\n")
        self.work(["packages/go/a", "packages/go/b", "packages/go/c"])
        fail_in_b = (
            "import os, sys; open('ran', 'w').close(); "
            "sys.exit(3 if os.getcwd().endswith('b') else 0)"
        )
        err = io.StringIO()
        status = cgm.run_each(
            self.root, [sys.executable, "-c", fail_in_b], self.env, {}, out=io.StringIO(), err=err
        )
        self.assertEqual(status, 3)
        self.assertIn("FAIL packages/go/b:", err.getvalue())
        self.assertTrue((self.root / "packages/go/a/ran").exists())
        self.assertFalse((self.root / "packages/go/c/ran").exists())

    def test_each_reports_a_missing_program_before_running_anything(self) -> None:
        out, err = io.StringIO(), io.StringIO()
        status = cgm.run_each(self.root, ["no-such-program-va104"], self.env, {}, out=out, err=err)
        self.assertEqual(status, 127)
        self.assertIn("no-such-program-va104 is not on PATH; nothing was run", err.getvalue())
        self.assertEqual(out.getvalue(), "")

    def test_each_finds_a_program_as_a_shell_would(self) -> None:
        # On Windows a .cmd shim (npm installs tools so), which subprocess
        # alone does not find; elsewhere an executable script.
        tools = self.root / ".tools"
        if os.name == "nt":
            write(tools / "va104tool.cmd", "@echo va104 %*> va104.seen\r\n@exit /b 0\r\n")
        else:
            write(tools / "va104tool", '#!/bin/sh\necho va104 "$@" > va104.seen\n')
            (tools / "va104tool").chmod(0o755)
        env = dict(self.env, PATH=str(tools) + os.pathsep + self.env.get("PATH", ""))
        status = cgm.run_each(self.root, ["va104tool", "x"], env, {}, out=io.StringIO())
        self.assertEqual(status, 0)
        seen = (self.root / "packages/go/b/va104.seen").read_text(encoding="utf-8")
        self.assertIn("va104 x", seen)

    def test_each_takes_a_command_containing_a_double_dash(self) -> None:
        args, each = cgm.parse_args([".", "--each", "go", "help", "--", "-x", "--build"])
        self.assertEqual(each, ["go", "help", "--", "-x", "--build"])
        self.assertFalse(args.build)

    def test_check_options_are_refused_with_list_or_each(self) -> None:
        for argv in (
            ["--list", "--build"],
            ["--jobs", "2", "--list"],
            ["--build", "--each", "go", "env"],
            ["--list", "--each", "go", "env"],
        ):
            with self.subTest(argv=argv), self.assertRaises(SystemExit) as e:
                cgm.parse_args(argv)
            self.assertEqual(e.exception.code, 2)


if __name__ == "__main__":
    unittest.main()
