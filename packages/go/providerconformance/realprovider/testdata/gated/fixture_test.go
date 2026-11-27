package fixture

// A fixture for the real-provider guard: parsed, never compiled or run.

import (
	"net/http"
	"os/exec"
	"testing"

	realprovider "example.invalid/realprovider"
)

func findTool() string {
	p, _ := exec.LookPath("whisper")
	return p
}

func helper() string { return findTool() }

func runReal(t *testing.T) { _ = helper() }

func TestDirect(t *testing.T) {
	realprovider.Require(t, "a fixture")
	_, _ = exec.LookPath("piper")
}

func TestIndirect(t *testing.T) {
	realprovider.Require(t, "a fixture")
	_ = helper()
}

func TestValue(t *testing.T) {
	realprovider.Require(t, "a fixture")
	t.Run("real", runReal)
}

func TestHTTP(t *testing.T) {
	realprovider.Require(t, "a fixture")
	_, _ = http.Get("http://127.0.0.1:11434/api/tags")
}

func TestCommand(t *testing.T) {
	realprovider.Require(t, "a fixture")
	_ = exec.Command("ollama", "serve")
}

func TestHarmless(t *testing.T) {
	_ = exec.Command("go", "version")
}

func BenchmarkDirect(b *testing.B) {
	realprovider.Require(b, "a fixture")
	_, _ = exec.LookPath("whisper-cli")
}

func FuzzDirect(f *testing.F) {
	realprovider.Require(f, "a fixture")
	_, _ = exec.LookPath("whisper-cli")
}
