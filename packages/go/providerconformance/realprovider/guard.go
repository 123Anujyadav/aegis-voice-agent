package realprovider

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// The guard: no test in a module can reach a real provider ungated.
// ---------------------------------------------------------------------------
//
// Each module that can hold provider tests runs CheckModule over its own
// tree (voice, voicesession, providerconformance). Static analysis of the test
// sources, without compiling them:
//
//   - a function REACHES a real provider if it looks up or starts a provider
//     executable by name (exec.LookPath, exec.Command, exec.CommandContext
//     with one of providerExecutables), or uses Go's default HTTP client
//     (http.DefaultClient, http.Get, Post, Head, PostForm) — a real network
//     client, where every legitimate test uses an httptest server's;
//   - a function that calls such a function, or passes it on as a value, is
//     tainted too, transitively, within the package;
//   - every tainted Test, Benchmark or Fuzz function must begin with
//     realprovider.Require; an Example has no testing.TB to gate, so a tainted
//     Example always fails.
//
// Its limits are docs/voice/TEST-SAFETY.md's: an executable named through a
// constant or variable, a helper outside a _test.go file or in another
// package, another network client, and a provider built with its own client
// on its default address are not seen. Code review holds the rule there.

// providerExecutables are the real tools a test must never look up, and so
// never start, without the opt-in. Test-only tools (go, ffmpeg) are not
// providers.
var providerExecutables = map[string]bool{
	"whisper": true, "whisper-cli": true, "whisper-cpp": true, "whisper-stream": true,
	"main": true, "piper": true, "ollama": true,
}

// Scan is what the guard found in a tree of test files.
type Scan struct {
	Tests   int      // Test, Benchmark, Fuzz and Example functions parsed
	Gated   []string // tests that reach a real provider and begin with Require
	Ungated []string // tests that reach one and do not: each is a failure
}

// ScanTests parses every _test.go file under root (skipping testdata and
// hidden directories) and classifies its tests.
func ScanTests(root string) (Scan, error) {
	fset := token.NewFileSet()
	byDir := map[string][]*ast.File{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		byDir[filepath.Dir(path)] = append(byDir[filepath.Dir(path)], f)
		return nil
	})
	if err != nil {
		return Scan{}, err
	}
	var s Scan
	for dir, files := range byDir {
		scanPackage(dir, files, &s)
	}
	sort.Strings(s.Gated)
	sort.Strings(s.Ungated)
	return s, nil
}

func scanPackage(dir string, files []*ast.File, s *Scan) {
	funcs := map[string][]*ast.FuncDecl{}
	for _, f := range files {
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			}
		}
	}
	tainted := taint(funcs)
	for name, fds := range funcs {
		for _, fd := range fds {
			if fd.Recv != nil || !entryPoint(name) {
				continue
			}
			s.Tests++
			if !tainted[name] {
				continue
			}
			id := filepath.ToSlash(dir) + ": " + name
			if gatedFirst(fd) {
				s.Gated = append(s.Gated, id)
			} else {
				s.Ungated = append(s.Ungated, id)
			}
		}
	}
}

// entryPoint reports a function go test runs: Test, Benchmark, Fuzz or
// Example, followed by nothing or by a character that is not a lower-case
// letter (go test's own rule).
func entryPoint(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			if rest == "" || rest[0] < 'a' || rest[0] > 'z' {
				return true
			}
		}
	}
	return false
}

// taint names every function in a package that reaches a real provider,
// directly or through another, to a fixed point.
func taint(funcs map[string][]*ast.FuncDecl) map[string]bool {
	tainted := map[string]bool{}
	for name, fds := range funcs {
		for _, fd := range fds {
			if reachesProvider(fd) {
				tainted[name] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for name, fds := range funcs {
			if tainted[name] {
				continue
			}
			for _, fd := range fds {
				if uses(fd, tainted) {
					tainted[name], changed = true, true
					break
				}
			}
		}
	}
	return tainted
}

// CheckModule fails tb if any test under root can reach a real provider
// without beginning with Require, or if the scan saw fewer tests than
// minTests (it is not scanning the module) or fewer gated tests than
// minGated (it stopped seeing the ones it knows).
func CheckModule(tb testing.TB, root string, minTests, minGated int) Scan {
	tb.Helper()
	s, err := ScanTests(root)
	if err != nil {
		tb.Fatalf("scanning %s: %v", root, err)
	}
	for _, u := range s.Ungated {
		tb.Errorf("%s can reach a real provider but does not begin with realprovider.Require", u)
	}
	if s.Tests < minTests {
		tb.Errorf("the guard parsed only %d tests under %s, want at least %d: it is not scanning the module",
			s.Tests, root, minTests)
	}
	if len(s.Gated) < minGated {
		tb.Errorf("the guard found %d gated real-provider tests, want at least %d: %v", len(s.Gated), minGated, s.Gated)
	}
	return s
}

// reachesProvider reports a function that can reach a real provider directly.
func reachesProvider(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			for _, f := range []string{"LookPath", "Command", "CommandContext"} {
				if isSelector(x.Fun, "exec", f) && namesProvider(x.Args) {
					found = true
				}
			}
			for _, f := range []string{"Get", "Post", "Head", "PostForm"} {
				if isSelector(x.Fun, "http", f) {
					found = true
				}
			}
		case *ast.SelectorExpr:
			if isSelector(x, "http", "DefaultClient") {
				found = true
			}
		}
		return !found
	})
	return found
}

// namesProvider reports a provider executable among a call's string-literal
// arguments (exec.Command's name may follow a context).
func namesProvider(args []ast.Expr) bool {
	for _, a := range args {
		if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if name, err := strconv.Unquote(lit.Value); err == nil && providerExecutables[name] {
				return true
			}
		}
	}
	return false
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

// uses reports whether fd uses any function or method named in names: calls
// it, or passes it on as a value (t.Run("x", probe), f := h.probe).
func uses(fd *ast.FuncDecl, names map[string]bool) bool {
	if fd.Body == nil {
		return false
	}
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			found = found || names[x.Name]
		case *ast.SelectorExpr:
			found = found || names[x.Sel.Name]
		}
		return !found
	})
	return found
}

// gatedFirst reports a test whose first statement is realprovider.Require.
func gatedFirst(fd *ast.FuncDecl) bool {
	if fd.Body == nil || len(fd.Body.List) == 0 {
		return false
	}
	es, ok := fd.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	c, ok := es.X.(*ast.CallExpr)
	return ok && isSelector(c.Fun, "realprovider", "Require")
}
