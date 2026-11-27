package realprovider

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// The guard: no test in the voice module can reach a real provider ungated.
// ---------------------------------------------------------------------------

// providerExecutables are the real tools a test must never look up, and so
// never start, without the opt-in. Test-only tools (go, ffmpeg) are not
// providers.
var providerExecutables = map[string]bool{
	"whisper": true, "whisper-cli": true, "whisper-cpp": true, "whisper-stream": true,
	"main": true, "piper": true, "ollama": true,
}

// reachesProvider reports a function that can reach a real provider directly:
// it looks up or starts a provider executable by name, or uses Go's default
// HTTP client (named, or through http.Get, Post, Head or PostForm) — a real
// network client, where every legitimate test uses an httptest server's.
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

// calls reports whether fd uses any function or method named in names: calls
// it, or passes it on as a value (t.Run("x", probe), f := h.probe).
func calls(fd *ast.FuncDecl, names map[string]bool) bool {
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

// TestGuard_EveryTestThatCanReachARealProviderIsGated parses every test in
// the voice module (this module's root is two levels up). In each package a
// function that reaches a real provider taints every function that calls it,
// transitively; every tainted Test must begin with realprovider.Require.
func TestGuard_EveryTestThatCanReachARealProviderIsGated(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	byDir := map[string][]*ast.File{}
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "testdata" || (strings.HasPrefix(name, ".") && name != "." && name != "..") {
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
		t.Fatal(err)
	}

	tests, gated := 0, 0
	for dir, files := range byDir {
		funcs := map[string][]*ast.FuncDecl{}
		for _, f := range files {
			for _, decl := range f.Decls {
				if fd, ok := decl.(*ast.FuncDecl); ok {
					funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
				}
			}
		}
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
					if calls(fd, tainted) {
						tainted[name], changed = true, true
						break
					}
				}
			}
		}
		for name, fds := range funcs {
			for _, fd := range fds {
				if fd.Recv != nil || !strings.HasPrefix(name, "Test") {
					continue
				}
				tests++
				if !tainted[name] {
					continue
				}
				if !gatedFirst(fd) {
					t.Errorf("%s: %s can reach a real provider but does not begin with realprovider.Require",
						dir, name)
					continue
				}
				gated++
			}
		}
	}
	// The six known real-provider tests: whispercli (3), the local end to
	// end run, the Ollama daemon probe and piper's availability. Fewer means
	// the guard stopped seeing them.
	if gated < 6 {
		t.Errorf("the guard found %d gated real-provider tests among %d, want at least 6", gated, tests)
	}
	if tests < 400 {
		t.Errorf("the guard parsed only %d tests: it is not scanning the module", tests)
	}
}

// TestRequire_FailsClosedWithoutTheOptIn proves an ordinary run cannot get
// past the gate: with the opt-in unset, or set to anything but "1", the test
// body never runs.
func TestRequire_FailsClosedWithoutTheOptIn(t *testing.T) {
	for _, value := range []string{"", "0", "true", "yes"} {
		t.Setenv(EnvVar, value)
		ran := false
		t.Run("opt-in="+value, func(t *testing.T) {
			Require(t, "a test placeholder")
			ran = true
		})
		if ran {
			t.Errorf("with %s=%q the gated body ran", EnvVar, value)
		}
	}
}

// With the opt-in, the gate opens — except under -short, which always wins.
func TestRequire_OpensOnlyWithTheOptIn(t *testing.T) {
	t.Setenv(EnvVar, "1")
	ran := false
	t.Run("opted-in", func(t *testing.T) {
		Require(t, "a test placeholder")
		ran = true
	})
	if ran == testing.Short() {
		t.Errorf("opted in, -short=%v: the gated body ran=%v", testing.Short(), ran)
	}
}
