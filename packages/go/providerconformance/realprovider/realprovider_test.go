package realprovider

import (
	"strings"
	"testing"
)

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

// The fixtures are the same five tests twice, differing only in each test's
// first line: realprovider.Require. Removing the gate is what makes every one
// of them a failure (testdata/gated, testdata/ungated). The five routes: a
// direct lookup, a helper chain, a helper passed as a value, the default HTTP
// client, and a process started by name.
var fixtureTests = []string{
	"BenchmarkDirect", "FuzzDirect",
	"TestCommand", "TestDirect", "TestHTTP", "TestIndirect", "TestValue",
}

func names(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, id[strings.LastIndex(id, " ")+1:])
	}
	return out
}

func TestGuard_RemovingAGateIsDetected(t *testing.T) {
	t.Parallel()
	gated, err := ScanTests("testdata/gated")
	if err != nil {
		t.Fatal(err)
	}
	ungated, err := ScanTests("testdata/ungated")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(gated.Gated), ","); got != strings.Join(fixtureTests, ",") || len(gated.Ungated) != 0 {
		t.Errorf("gated fixtures: gated %v, ungated %v; want all %d gated", gated.Gated, gated.Ungated, len(fixtureTests))
	}
	if got := strings.Join(names(ungated.Ungated), ","); got != strings.Join(fixtureTests, ",") || len(ungated.Gated) != 0 {
		t.Errorf("ungated fixtures: ungated %v, gated %v; want all %d caught", ungated.Ungated, ungated.Gated, len(fixtureTests))
	}
	// A test that reaches nothing real needs no gate.
	if gated.Tests != 8 || ungated.Tests != 8 {
		t.Errorf("parsed %d and %d tests, want 8 each (seven routes and one harmless)", gated.Tests, ungated.Tests)
	}
}

// An Example cannot begin with Require: one that reaches a real provider is
// always reported. A function that only looks like an entry point is not one.
func TestGuard_AnExampleThatReachesAProviderIsReported(t *testing.T) {
	t.Parallel()
	s, err := ScanTests("testdata/example")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(s.Ungated), ","); got != "ExampleDirect" || len(s.Gated) != 0 || s.Tests != 2 {
		t.Errorf("examples: ungated %v, gated %v, %d parsed; want only ExampleDirect caught, 2 parsed",
			s.Ungated, s.Gated, s.Tests)
	}
}

// CheckModule reports each ungated test as a failure: exercised on a
// recording TB so this test itself does not fail.
func TestGuard_CheckModuleFailsOnAnUngatedTest(t *testing.T) {
	t.Parallel()
	rec := &recordingTB{TB: t}
	CheckModule(rec, "testdata/ungated", 1, 0)
	if len(rec.errors) != len(fixtureTests) {
		t.Errorf("CheckModule reported %d failures on the ungated fixtures, want %d: %v",
			len(rec.errors), len(fixtureTests), rec.errors)
	}
	rec = &recordingTB{TB: t}
	CheckModule(rec, "testdata/gated", 1, 5)
	if len(rec.errors) != 0 {
		t.Errorf("CheckModule failed the gated fixtures: %v", rec.errors)
	}
}

type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, format)
}
