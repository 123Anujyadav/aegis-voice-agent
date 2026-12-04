// Package diskguard is a static check that a module's production code does not
// create or write files, except where a named exception says why.
//
// It exists as evidence for ADR-0041: R1 and R2 move caller audio processing
// out of media-relay, whose invariant I9 says it never writes audio to disk
// (ARCHITECTURE_FREEZE.md §3), and into the voice pipeline and the session
// actor. A module that calls CheckModule from a test fails the moment its
// production code gains a disk write that nobody has reviewed.
//
// # What it sees, and what it does not
//
// It parses every non-test .go file under the module root, skipping testdata
// and hidden directories, and reports references to the os and io/ioutil
// functions in WriteFuncs, imported under their own names. An exception names
// the exact calls one file may make, so a further write in an excepted file is
// still reported. It does not see:
//   - a write made by a child process, such as a local model binary;
//   - a write made inside another module the code calls;
//   - a write through a renamed or dot import, a function value obtained
//     elsewhere, reflection, or syscall;
//   - writes through an *os.Root or *os.File method once obtained (the call
//     that obtains one, such as os.OpenRoot, os.Create or os.OpenFile, is
//     reported);
//   - logging configured to a file elsewhere.
//
// It is therefore a guard against the common mistake, not a proof. The limits
// are repeated in docs/voice/ADR-0041-TECHNICAL-EVIDENCE.md.
//
// The package uses only the standard library, like realprovider beside it.
package diskguard

import (
	"fmt"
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

// WriteFuncs are the calls that create, write or rearrange files, by package.
var WriteFuncs = map[string]map[string]bool{
	"os": {
		"Create": true, "CreateTemp": true, "OpenFile": true, "WriteFile": true,
		"Mkdir": true, "MkdirAll": true, "MkdirTemp": true, "Rename": true,
		"Symlink": true, "Link": true, "Truncate": true, "Chmod": true,
		"Chown": true, "Lchown": true, "Chtimes": true, "CopyFS": true,
		"OpenRoot": true, "OpenInRoot": true,
	},
	"ioutil": {"WriteFile": true, "TempFile": true, "TempDir": true},
}

// importPaths maps the import paths WriteFuncs covers to their package names.
var importPaths = map[string]string{"os": "os", "io/ioutil": "ioutil"}

// Write is one disk write found in a source file.
type Write struct {
	// File is the slash-separated path relative to the scanned root.
	File string
	// Line is the 1-based line of the call.
	Line int
	// Call is "pkg.Func".
	Call string
}

func (w Write) String() string { return w.File + ":" + strconv.Itoa(w.Line) + ": " + w.Call }

// Scan returns every disk write in the non-test Go files under root, in order.
func Scan(root string) ([]Write, error) {
	var out []Write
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
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		src, err := parseFile(path, nil)
		if err != nil {
			return err
		}
		out = append(out, writesIn(src.fset, src.file, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("diskguard: scanning %s: %w", root, err)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, nil
}

// ScanSource returns the disk writes in one source text, named name.
func ScanSource(name, src string) ([]Write, error) {
	parsed, err := parseFile(name, src)
	if err != nil {
		return nil, fmt.Errorf("diskguard: parsing %s: %w", name, err)
	}
	return writesIn(parsed.fset, parsed.file, name), nil
}

// CheckModule fails tb for every disk write under root that no exception
// allows, and for every allowed call that is no longer made, so the list keeps
// describing the code. The exceptions argument maps a file path relative to
// root to the exact calls it may make ("os.OpenFile"), one entry per
// occurrence.
func CheckModule(tb testing.TB, root string, exceptions map[string][]string) []Write {
	tb.Helper()

	found, err := Scan(root)
	if err != nil {
		tb.Fatal(err)
	}

	allowed := map[string]map[string]int{}
	for file, calls := range exceptions {
		allowed[file] = map[string]int{}
		for _, c := range calls {
			allowed[file][c]++
		}
	}
	for _, w := range found {
		if allowed[w.File][w.Call] > 0 {
			allowed[w.File][w.Call]--
			continue
		}
		tb.Errorf("production code writes to disk: %s\n"+
			"  ADR-0041 moves caller audio into this process; a new disk write is "+
			"a privacy decision (invariant I9), not a test fix. See "+
			"docs/voice/ADR-0041-TECHNICAL-EVIDENCE.md.", w)
	}

	files := make([]string, 0, len(allowed))
	for file := range allowed {
		files = append(files, file)
	}
	sort.Strings(files)
	for _, file := range files {
		calls := make([]string, 0, len(allowed[file]))
		for call := range allowed[file] {
			calls = append(calls, call)
		}
		sort.Strings(calls)
		for _, call := range calls {
			if n := allowed[file][call]; n > 0 {
				tb.Errorf("the disk-write exception for %s allows %d more %s than the "+
					"file makes; remove the stale entry", file, n, call)
			}
		}
	}
	return found
}

type parsed struct {
	fset *token.FileSet
	file *ast.File
}

func parseFile(name string, src any) (parsed, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return parsed{}, err
	}
	return parsed{fset: fset, file: file}, nil
}

func writesIn(fset *token.FileSet, file *ast.File, rel string) []Write {
	// Only a package imported under its own name is matched (a stated limit).
	imported := map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name, ok := importPaths[path]
		if !ok {
			continue
		}
		// An explicit name equal to the package's own (os "os") is the same
		// import; any other name, or a dot import, is a stated limit.
		if imp.Name != nil && imp.Name.Name != name {
			continue
		}
		imported[name] = true
	}
	if len(imported) == 0 {
		return nil
	}

	var out []Write
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || !imported[pkg.Name] || !WriteFuncs[pkg.Name][sel.Sel.Name] {
			return true
		}
		out = append(out, Write{
			File: rel,
			Line: fset.Position(sel.Pos()).Line,
			Call: pkg.Name + "." + sel.Sel.Name,
		})
		return true
	})
	return out
}
