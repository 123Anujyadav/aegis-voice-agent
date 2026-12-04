package app

import (
	"context"
	"errors"
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/dpop"
)

// Independent AI review of #328, finding 1: a session store that cannot
// answer is ErrIdentityStoreUnavailable (503), never a plain error (500) and
// never ErrInvalidToken (401), on the token-issuance and deletion paths.

func TestIssueBoundAccessToken_StoreFaultIsUnavailable(t *testing.T) {
	mem := NewMemoryIdentityRepository()
	f := &sessionFaultRepo{MemoryIdentityRepository: mem}
	r := newFaultRig(t, f, mem)
	ctx := context.Background()

	f.fail = errors.New("connection reset")
	if _, err := r.svc.issueBoundAccessToken(ctx, r.sess.SessionID); !errors.Is(err, ErrIdentityStoreUnavailable) || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("store fault: err = %v, want ErrIdentityStoreUnavailable only", err)
	}
	f.fail = ErrInvalidToken
	if _, err := r.svc.issueBoundAccessToken(ctx, r.sess.SessionID); !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrIdentityStoreUnavailable) {
		t.Fatalf("vanished session: err = %v, want ErrInvalidToken only", err)
	}
	f.fail = nil
	if _, err := r.svc.issueBoundAccessToken(ctx, r.sess.SessionID); err != nil {
		t.Fatalf("after the fault: %v", err)
	}
}

// receiptFaultRepo also fails the erasure-receipt read when armed.
type receiptFaultRepo struct {
	sessionFaultRepo
	receiptErr error
}

func (f *receiptFaultRepo) ErasureReceipt(ctx context.Context, sessionID string) (string, bool, error) {
	if f.receiptErr != nil {
		return "", false, f.receiptErr
	}
	return f.MemoryIdentityRepository.ErasureReceipt(ctx, sessionID)
}

func TestDeleteAccount_StoreFaultsAreUnavailable(t *testing.T) {
	mem := NewMemoryIdentityRepository()
	f := &receiptFaultRepo{sessionFaultRepo: sessionFaultRepo{MemoryIdentityRepository: mem}}
	r := newEnrollRig(t, f, mem, dpop.NewMemoryReplayStore()).withRefresh(t, dpop.NewMemoryReplayStore()).withDeletion(t, dpop.NewMemoryReplayStore())
	ctx := context.Background()
	k := deviceKey(t)
	sess := r.enrolKey(ctx, t, "req_a", k)

	// The session read fails: 503, nothing erased.
	f.fail = errors.New("connection reset")
	err := r.svc.DeleteAccountWithDeviceProof(ctx, sess.SessionID, sess.RefreshToken, "POST", r.deletionProof(t, k, "d1"))
	if !errors.Is(err, ErrIdentityStoreUnavailable) || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("session read fault: err = %v, want ErrIdentityStoreUnavailable only", err)
	}

	// The session is gone and the receipt read fails after a verified proof:
	// 503, not a 500 and not a 401.
	f.fail = ErrInvalidToken
	f.receiptErr = errors.New("connection reset")
	err = r.svc.DeleteAccountWithDeviceProof(ctx, sess.SessionID, sess.RefreshToken, "POST", r.deletionProof(t, k, "d2"))
	if !errors.Is(err, ErrIdentityStoreUnavailable) || errors.Is(err, ErrInvalidToken) {
		t.Fatalf("receipt read fault: err = %v, want ErrIdentityStoreUnavailable only", err)
	}

	// With the store answering again, the deletion goes through.
	f.fail, f.receiptErr = nil, nil
	if err := r.svc.DeleteAccountWithDeviceProof(ctx, sess.SessionID, sess.RefreshToken, "POST", r.deletionProof(t, k, "d3")); err != nil {
		t.Fatalf("after the faults: %v", err)
	}
}
