package voice

import (
	"testing"

	realprovider "github.com/callscreen/callscreen-platform/packages/go/providerconformance/realprovider"
)

// TestRealProviderGuard_VoiceModule runs the real-provider guard over this whole
// module (VA-10.1, VA-10.2): no test here may reach a real speech or model
// provider without beginning with realprovider.Require. Six tests are gated today: whispercli's three, the local end-to-end run, the
// Ollama daemon probe and piper's runtime lookup.
func TestRealProviderGuard_VoiceModule(t *testing.T) {
	t.Parallel()
	realprovider.CheckModule(t, ".", 400, 6)
}
