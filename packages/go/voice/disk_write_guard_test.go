package voice

import (
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/providerconformance/diskguard"
)

// TestEvidence_ProductionCodeWritesNoFilesOutsideTheListedExceptions is
// ADR-0041 evidence for invariant I9: R1 and R2 move caller audio processing
// into this pipeline, so a disk write anywhere in this module is a privacy
// decision, not an implementation detail. The guard's limits are in the
// diskguard package documentation.
func TestEvidence_ProductionCodeWritesNoFilesOutsideTheListedExceptions(t *testing.T) {
	t.Parallel()

	diskguard.CheckModule(t, ".", map[string][]string{
		// The openai-whisper command-line tool is batch only and reads a FILE.
		// The adapter creates a fresh os.MkdirTemp directory and buffers one
		// utterance of caller audio in utterance.wav (mode 0600) inside it; the
		// child process it starts (--output_dir, --output_format txt) also
		// writes the transcript, the caller's words, as a text file there. The
		// directory is removed on Close. A process crash before Close leaves
		// both files on disk. It is a development convenience, not a real-time
		// recogniser (package documentation).
		"providers/whispercli/whispercli.go": {"os.MkdirTemp", "os.OpenFile"},
	})
}
