package httpapi

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/callscreen/callscreen-platform/services/go/identity/internal/app"
	"github.com/callscreen/callscreen-platform/services/go/identity/internal/routes"
)

func refreshOpBody(sessionID, token, op string) string {
	return fmt.Sprintf(`{"sessionId":%q,"refreshToken":%q,"operationId":%q}`, sessionID, token, op)
}

// ADR-0039 over HTTP: a refresh whose response is lost, retried with the same
// operationId, the starting token and a fresh proof, gets 200 and NEW tokens,
// counted as a recovery, not reuse. A retry without the id is reuse. A
// malformed id is refused before the proof is spent.
func TestHTTP_RefreshRecoveryAfterALostResponse(t *testing.T) {
	r := newRig(t, true)
	r.m.Instrument(r.svc)
	k := deviceKey(t)
	sid, t0 := r.enrol(t, k)
	const op = "00112233445566778899aabbccddeeff"

	for _, bad := range []string{"short", "00112233445566778899AABBCCDDEEFF", op + "00"} {
		wantProblem(t, r.post(t, routes.Refresh, refreshOpBody(sid, t0, bad), proof(t, k, k, "kept", "POST", refreshURL, time.Now())),
			http.StatusBadRequest, "ERR_INVALID_INPUT")
	}
	// The proof above was never verified (the body is checked first), so it
	// is still good here.
	first := r.post(t, routes.Refresh, refreshOpBody(sid, t0, op), proof(t, k, k, "kept", "POST", refreshURL, time.Now()))
	if first.code != http.StatusOK {
		t.Fatalf("first refresh: %d %s", first.code, first.raw)
	}
	lost := first.body["refreshToken"]

	retry := r.post(t, routes.Refresh, refreshOpBody(sid, t0, op), proof(t, k, k, "r2", "POST", refreshURL, time.Now()))
	if retry.code != http.StatusOK || retry.body["refreshToken"] == lost || retry.body["refreshToken"] == t0 {
		t.Fatalf("retry: %d %s, want 200 with a new token", retry.code, retry.raw)
	}
	if got := r.m.security.Value(string(app.EventRefreshRecovered)); got != 1 {
		t.Fatalf("recoveries = %d, want 1", got)
	}
	if got := r.m.security.Value(string(app.EventRefreshTokenReused)); got != 0 {
		t.Fatalf("reuse alarms = %d, want 0", got)
	}

	wantProblem(t, r.post(t, routes.Refresh, refreshBody(sid, t0), proof(t, k, k, "r3", "POST", refreshURL, time.Now())),
		http.StatusUnauthorized, "ERR_INVALID_TOKEN")
	if got := r.m.security.Value(string(app.EventRefreshTokenReused)); got != 1 {
		t.Fatalf("reuse without the id: alarms = %d, want 1", got)
	}
}
