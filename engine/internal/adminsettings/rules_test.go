package adminsettings

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
)

// A spent invite-acceptance budget answers 429 and says, in Retry-After, the seconds its message names.
func TestInviteLimitSaysWhenToComeBack(t *testing.T) {
	x := newShop(t, "settings-retry", "{}")
	x.texts("insert into admin_user (email, password_hash) values ('retry@example.com', '" + auth.HashPassword("the right password 1") + "') returning id::text")
	x.texts("insert into staff_invite (store_id, email, role, token_hash, expires_at) values ($store, 'retry@example.com', 'staff', encode(sha256('retry'), 'hex'), '2099-01-01') returning id::text")
	for range 40 {
		r := httptest.NewRequest("POST", "/v1/admin/staff/accept", strings.NewReader(`{"token":"retry","currentPassword":"not the password"}`))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		x.h.ServeHTTP(rec, r)
		if rec.Code != 429 {
			continue
		}
		after := rec.Header().Get("Retry-After")
		if after == "" || !strings.Contains(rec.Body.String(), "try again in "+after+"s") {
			t.Fatalf("Retry-After %q, answer %s", after, rec.Body)
		}
		return
	}
	t.Fatal("the budget was never spent")
}
