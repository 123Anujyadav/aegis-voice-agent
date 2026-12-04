package providerconformance

import (
	"testing"

	realprovider "github.com/callscreen/callscreen-platform/packages/go/providerconformance/realprovider"
)

// TestRealProviderGuard_ProviderconformanceModule runs the real-provider guard over this whole
// module (VA-10.1, VA-10.2): no test here may reach a real speech or model
// provider without beginning with realprovider.Require. None is gated today: the kit runs its suites against stand-ins only, and the
// guard keeps it so. Its own fixtures, under testdata, are not scanned.
func TestRealProviderGuard_ProviderconformanceModule(t *testing.T) {
	t.Parallel()
	realprovider.CheckModule(t, ".", 15, 0)
}
