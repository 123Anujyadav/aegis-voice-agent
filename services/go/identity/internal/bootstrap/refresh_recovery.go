package bootstrap

import (
	"fmt"
	"strings"
	"time"

	"github.com/callscreen/callscreen-platform/services/go/identity/internal/app"
)

// RefreshRecoveryWindowVariable optionally sets how long a refresh operation
// can be recovered after a lost response (ADR-0039): a Go duration between 1m
// and 24h, such as "30m". Unset is app.DefaultRefreshRecoveryWindow (24h).
const RefreshRecoveryWindowVariable = EnvPrefix + "_REFRESH_RECOVERY_WINDOW"

// resolveRefreshRecoveryWindow reads RefreshRecoveryWindowVariable: zero when
// unset (the service's default), else the validated window. A blank, padded,
// unparsable or out-of-range value refuses startup.
func resolveRefreshRecoveryWindow(lookup func(string) (string, bool)) (time.Duration, error) {
	v, ok := lookup(RefreshRecoveryWindowVariable)
	if !ok {
		return 0, nil
	}
	if strings.TrimSpace(v) == "" || strings.TrimSpace(v) != v {
		return 0, fmt.Errorf("%w: %s is blank or padded", ErrInvalidConfig, RefreshRecoveryWindowVariable)
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < app.MinRefreshRecoveryWindow || d > app.MaxRefreshRecoveryWindow {
		return 0, fmt.Errorf("%w: %s must be a duration between %s and %s", ErrInvalidConfig,
			RefreshRecoveryWindowVariable, app.MinRefreshRecoveryWindow, app.MaxRefreshRecoveryWindow)
	}
	return d, nil
}

// installRefreshRecoveryWindow applies a resolved window; zero keeps the
// service's default.
func installRefreshRecoveryWindow(svc *app.IdentityService, d time.Duration) error {
	if d == 0 {
		return nil
	}
	if err := svc.SetRefreshRecoveryWindow(d); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidConfig, RefreshRecoveryWindowVariable, err)
	}
	return nil
}
