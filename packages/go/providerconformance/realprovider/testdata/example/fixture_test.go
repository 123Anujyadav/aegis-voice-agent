package fixture

// A fixture for the real-provider guard: parsed, never compiled or run. An
// Example has no testing.TB, so it cannot be gated: one that reaches a real
// provider always fails the guard.

import (
	"fmt"
	"os/exec"
)

func ExampleDirect() {
	_, _ = exec.LookPath("piper")
}

func ExampleHarmless() {
	fmt.Println("ok")
	// Output: ok
}

// Examplelower is not an example: go test's rule needs a capital, a digit or
// an underscore after the prefix, or nothing.
func Examplelower() {
	_, _ = exec.LookPath("piper")
}
