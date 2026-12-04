package voicesession

import (
	"testing"

	realprovider "github.com/callscreen/callscreen-platform/packages/go/providerconformance/realprovider"
)

// TestRealProviderGuard_VoicesessionModule runs the real-provider guard over
// this whole module (VA-10.1, VA-10.2): no test here may reach a real speech or
// model provider without beginning with realprovider.Require. None is gated
// today: the session runs on stand-ins only, and the guard keeps it so. The
// floor sits below the module's count so that merging tests does not trip it.
func TestRealProviderGuard_VoicesessionModule(t *testing.T) {
	t.Parallel()
	realprovider.CheckModule(t, ".", 90, 0)
}
