package voicesession

import (
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/providerconformance/diskguard"
)

// TestEvidence_ProductionCodeWritesNoFiles is ADR-0041 evidence for invariant
// I9 and for R3: the session actor holds a call's words in memory only, so its
// production code may not write any file. There are no exceptions.
func TestEvidence_ProductionCodeWritesNoFiles(t *testing.T) {
	t.Parallel()

	diskguard.CheckModule(t, ".", nil)
}
