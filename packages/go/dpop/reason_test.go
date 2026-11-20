package dpop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// F1 option E: every refusal carries a reason from a closed set, its text is
// unchanged, and anything that is not a refusal is ReasonOther.
func TestRefusalReason_EachRefusalIsClassified(t *testing.T) {
	k := newDeviceKey(t)
	other := newDeviceKey(t)
	v := newVerifier(t, NewMemoryReplayStore(), t0)
	claims := func(mut func(map[string]any)) map[string]any {
		c := goodClaims("jti-"+fmt.Sprint(time.Now().UnixNano()), t0)
		if mut != nil {
			mut(c)
		}
		return c
	}
	cases := map[string]struct {
		proof, method string
		want          Reason
	}{
		"not a JWS":     {"garbage", "POST", ReasonMalformed},
		"bad signature": {makeProof(t, other, goodHeader(t, k), claims(nil)), "POST", ReasonSignature},
		"wrong method":  {makeProof(t, k, goodHeader(t, k), claims(nil)), "GET", ReasonMethod},
		"wrong URL":     {makeProof(t, k, goodHeader(t, k), claims(func(c map[string]any) { c["htu"] = testHTU + "x" })), "POST", ReasonURL},
		"stale":         {makeProof(t, k, goodHeader(t, k), claims(func(c map[string]any) { c["iat"] = t0.Add(-2 * time.Minute).Unix() })), "POST", ReasonStale},
		"in the future": {makeProof(t, k, goodHeader(t, k), claims(func(c map[string]any) { c["iat"] = t0.Add(time.Minute).Unix() })), "POST", ReasonFuture},
		"missing iat":   {makeProof(t, k, goodHeader(t, k), claims(func(c map[string]any) { delete(c, "iat") })), "POST", ReasonMalformed},
	}
	for name, c := range cases {
		_, err := v.Verify(context.Background(), c.proof, c.method)
		if !errors.Is(err, ErrInvalidProof) {
			t.Fatalf("%s: err = %v, want ErrInvalidProof", name, err)
		}
		if got := RefusalReason(err); got != c.want {
			t.Errorf("%s: reason = %q, want %q (%v)", name, got, c.want, err)
		}
		if !strings.HasPrefix(err.Error(), "dpop: invalid proof: ") {
			t.Errorf("%s: text changed: %q", name, err)
		}
	}
}

func TestRefusalReason_ReplayKeyMismatchAndOthers(t *testing.T) {
	k := newDeviceKey(t)
	v := newVerifier(t, NewMemoryReplayStore(), t0)
	p := makeProof(t, k, goodHeader(t, k), goodClaims("jti-replay", t0))
	if _, err := v.Verify(context.Background(), p, "POST"); err != nil {
		t.Fatal(err)
	}
	_, err := v.Verify(context.Background(), p, "POST")
	if got := RefusalReason(err); got != ReasonReplayed {
		t.Errorf("replay: reason = %q, want replayed", got)
	}
	wrapped := fmt.Errorf("identity: invalid device-key proof: %w", ErrKeyMismatch)
	if !errors.Is(wrapped, ErrInvalidProof) || RefusalReason(wrapped) != ReasonWrongKey {
		t.Errorf("ErrKeyMismatch: reason = %q, matches ErrInvalidProof = %v", RefusalReason(wrapped), errors.Is(wrapped, ErrInvalidProof))
	}
	for _, e := range []error{nil, errors.New("store down"), ErrReplayUnavailable, ErrInvalidProof} {
		if got := RefusalReason(e); got != ReasonOther {
			t.Errorf("%v: reason = %q, want other", e, got)
		}
	}
	seen := map[Reason]bool{}
	for _, r := range Reasons {
		if seen[r] || r == "" || strings.ToLower(string(r)) != string(r) {
			t.Errorf("reason %q is duplicated, empty or not lower case", r)
		}
		seen[r] = true
	}
}
