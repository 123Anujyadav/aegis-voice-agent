package diskguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanSource_FindsWritesAndIgnoresReads(t *testing.T) {
	t.Parallel()

	src := `package x
import (
	"io/ioutil"
	"os"
)
func f() {
	_, _ = os.Create("a")
	_ = os.WriteFile("b", nil, 0o600)
	_ = ioutil.WriteFile("c", nil, 0o600)
	_, _ = os.MkdirTemp("", "d")
	_, _ = os.Open("reading is fine")
	_, _ = os.ReadFile("so is this")
}
`
	got, err := ScanSource("x.go", src)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x.go:7: os.Create", "x.go:8: os.WriteFile", "x.go:9: ioutil.WriteFile", "x.go:10: os.MkdirTemp"}
	if len(got) != len(want) {
		t.Fatalf("found %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("write %d = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestScanSource_ALocalIdentifierNamedOsIsNotThePackage(t *testing.T) {
	t.Parallel()

	src := `package x
type fake struct{}
func (fake) Create(string) {}
func f() {
	var os fake
	os.Create("not the os package: it is not imported")
}
`
	got, err := ScanSource("x.go", src)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("found %v in a file that does not import os", got)
	}
}

func TestScan_SkipsTestFilesAndTestdata(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writer := "package p\nimport \"os\"\nfunc f() { _, _ = os.Create(\"x\") }\n"
	write("prod.go", writer)
	write("prod_test.go", writer)
	write("testdata/fixture.go", writer)
	write("sub/deeper.go", writer)

	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, w := range got {
		files = append(files, w.File)
	}
	if strings.Join(files, ",") != "prod.go,sub/deeper.go" {
		t.Fatalf("scanned %v, want prod.go and sub/deeper.go only", files)
	}
}

// recordingTB captures CheckModule's failures instead of failing this test.
type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, format)
}

func TestCheckModule_FlagsUnlistedWritesAndStaleExceptions(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	body := "package p\nimport \"os\"\nfunc f() { _, _ = os.Create(\"x\") }\n"
	if err := os.WriteFile(filepath.Join(root, "writer.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTB{TB: t}
	CheckModule(rec, root, map[string][]string{"gone.go": {"os.Create"}})
	if len(rec.errors) != 2 {
		t.Fatalf("got %d failures, want 2 (an unlisted write and a stale exception): %v",
			len(rec.errors), rec.errors)
	}

	rec = &recordingTB{TB: t}
	CheckModule(rec, root, map[string][]string{"writer.go": {"os.Create"}})
	if len(rec.errors) != 0 {
		t.Fatalf("a listed write failed the check: %v", rec.errors)
	}
}

// An exception allows exact calls, not a whole file: a second write added to
// an excepted file is reported.
func TestCheckModule_AnExceptionCoversItsCallsNotTheWholeFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	body := "package p\nimport \"os\"\nfunc f() {\n\t_, _ = os.Create(\"x\")\n\t_ = os.WriteFile(\"y\", nil, 0o600)\n}\n"
	if err := os.WriteFile(filepath.Join(root, "writer.go"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &recordingTB{TB: t}
	CheckModule(rec, root, map[string][]string{"writer.go": {"os.Create"}})
	if len(rec.errors) != 1 {
		t.Fatalf("got %d failures, want 1 (the unlisted os.WriteFile): %v", len(rec.errors), rec.errors)
	}
}

func TestScanSource_ExplicitSameNameImportAndNewerWriters(t *testing.T) {
	t.Parallel()

	src := "package x\nimport os \"os\"\nfunc f() {\n\t_ = os.CopyFS(\"d\", nil)\n\t_, _ = os.OpenRoot(\"r\")\n}\n"
	got, err := ScanSource("x.go", src)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("found %v, want os.CopyFS and os.OpenRoot under an explicit os import", got)
	}
}
