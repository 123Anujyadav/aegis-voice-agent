package bootstrap

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/services/go/identity/internal/app"
)

// CS_IDENTITY_REFRESH_RECOVERY_WINDOW (ADR-0039): unset keeps the default; a
// valid duration in [1m, 24h] is applied; anything else refuses startup.
func TestRefreshRecoveryWindow(t *testing.T) {
	lookup := func(v string, set bool) func(string) (string, bool) {
		return func(name string) (string, bool) {
			if name == RefreshRecoveryWindowVariable && set {
				return v, true
			}
			return "", false
		}
	}
	if d, err := resolveRefreshRecoveryWindow(lookup("", false)); d != 0 || err != nil {
		t.Fatalf("unset: (%s, %v)", d, err)
	}
	for v, want := range map[string]time.Duration{"1m": time.Minute, "30m": 30 * time.Minute, "24h": 24 * time.Hour} {
		if d, err := resolveRefreshRecoveryWindow(lookup(v, true)); d != want || err != nil {
			t.Errorf("%q: (%s, %v), want %s", v, d, err, want)
		}
	}
	for _, v := range []string{"", " 30m", "30m ", "30", "59s", "24h1s", "-1h", "forever"} {
		_, err := resolveRefreshRecoveryWindow(lookup(v, true))
		if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), RefreshRecoveryWindowVariable) {
			t.Errorf("%q: err = %v", v, err)
		}
	}

	svc := app.NewIdentityService(app.NewMemoryIdentityRepository(), []byte("k"))
	if err := installRefreshRecoveryWindow(svc, 0); err != nil {
		t.Fatal(err)
	}
	if err := installRefreshRecoveryWindow(svc, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := installRefreshRecoveryWindow(svc, time.Second); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("out of range: err = %v", err)
	}
}
