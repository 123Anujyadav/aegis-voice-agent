package pgstore

import (
	"strings"
	"testing"

	"github.com/callscreen/callscreen-platform/packages/go/pgshared"
)

// The session status view (ADR-0038, migration 0014) against PostgreSQL: it
// exposes exactly five columns, and what edge-api reads through it follows the
// session: live, revoked, gone.
func TestSessionStatusView_Postgres_FollowsTheSession(t *testing.T) {
	env := requirePostgres(t)
	if err := pgshared.CheckSessionStatusSchema(ctx, env.poolB); err != nil {
		t.Fatalf("schema check: %v", err)
	}
	var cols []string
	rows, err := env.poolB.Query(ctx, `SELECT column_name::text FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'identity_session_status' ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c string
		if serr := rows.Scan(&c); serr != nil {
			t.Fatal(serr)
		}
		cols = append(cols, c)
	}
	rows.Close()
	if got := strings.Join(cols, ","); got != "session_id,subscriber_id,device_key_thumbprint,is_revoked,expires_at" {
		t.Fatalf("view columns = %s", got)
	}

	r := newRecoveryReplicas(t, env)
	store := pgshared.NewSessionStatusStore(env.poolB)
	st, found, err := store.SessionStatus(ctx, r.sess.SessionID)
	if err != nil || !found {
		t.Fatalf("live session: (%v, %v)", found, err)
	}
	stored, err := NewRepository(env.poolA).GetSession(ctx, r.sess.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Subject != stored.SubscriberID || st.DeviceKeyThumbprint != stored.DeviceKeyThumbprint || st.Revoked ||
		!st.ExpiresAt.Equal(stored.ExpiresAt) {
		t.Fatalf("status = %+v, stored = %+v", st, stored)
	}
	if err := NewRepository(env.poolA).RevokeSession(ctx, r.sess.SessionID); err != nil {
		t.Fatal(err)
	}
	if st, found, err := store.SessionStatus(ctx, r.sess.SessionID); err != nil || !found || !st.Revoked {
		t.Fatalf("after revocation: (%+v, %v, %v)", st, found, err)
	}
	if _, err := env.poolA.Exec(ctx, `DELETE FROM identity_sessions WHERE session_id = $1`, r.sess.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.SessionStatus(ctx, r.sess.SessionID); err != nil || found {
		t.Fatalf("after deletion: (%v, %v)", found, err)
	}
	if _, found, err := store.SessionStatus(ctx, "sess_unknown"); err != nil || found {
		t.Fatalf("unknown: (%v, %v)", found, err)
	}
}
