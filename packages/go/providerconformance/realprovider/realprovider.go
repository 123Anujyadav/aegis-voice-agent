// Package realprovider gates the tests that would invoke a real speech or model
// provider: a real whisper, whisper.cpp or piper executable, a downloaded
// model, or a local or remote model service (VA-10.1).
//
// # Why a gate, and not -short
//
// These tests used to skip only under -short. One run without it invoked the
// real local Whisper tool, which nobody had approved (OD-17): a safeguard that
// depends on remembering a flag is not one. Now every such test calls Require
// first, and an ordinary run — with or without -short — never invokes a real
// provider. The guard (guard.go, CheckModule) fails a module's test suite if
// a test that can reach a real provider does not; voice, voicesession and
// providerconformance each run it over their own tree (VA-10.2).
//
// # Why here
//
// One gate and one guard for every module, so the policy cannot drift. This
// module is the provider test kit already, it depends on no voice code, and
// this package uses only the standard library: the adapters that import the
// kit gain nothing from it.
//
// # Opting in
//
// Deliberately, and only where the owner has approved the provider:
//
//	VOICE_REAL_PROVIDER_TESTS=1 go test -run <TestName> ./...
//
// -short still wins: under -short nothing real runs even with the opt-in.
package realprovider

import (
	"os"
	"testing"
)

// EnvVar is the explicit opt-in. Only the value "1" opts in.
const EnvVar = "VOICE_REAL_PROVIDER_TESTS"

// Require stops the calling test, before it touches anything real, unless the
// developer has deliberately opted in. It fails closed: without the opt-in the
// test does not run, and its skip message says what it would have invoked and
// how to opt in. The what argument names the real provider, never anything of
// a caller's.
func Require(tb testing.TB, what string) {
	tb.Helper()
	if os.Getenv(EnvVar) != "1" {
		tb.Skipf("REAL PROVIDER TEST NOT RUN: it would invoke %s. Real providers run only when "+
			"opted in deliberately with %s=1, and only where the owner has approved the provider "+
			"(OD-17 for speech models). Ordinary test runs never invoke one.", what, EnvVar)
	}
	if testing.Short() {
		tb.Skipf("REAL PROVIDER TEST NOT RUN under -short: it would invoke %s.", what)
	}
}
