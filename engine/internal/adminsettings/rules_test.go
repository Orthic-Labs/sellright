package adminsettings

import (
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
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

// The staff page saves its whole list of grants at once: one key the engine does not know and none of them can be saved.
func TestEveryGrantOnTheStaffPageCanBeSaved(t *testing.T) {
	page, err := os.ReadFile("../../../packages/admin/src/pages/staff-permissions.tsx")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, m := range regexp.MustCompile(`\{ key: '([a-z_]+)', label: `).FindAllStringSubmatch(string(page), -1) {
		keys = append(keys, m[1])
	}
	if len(keys) < 9 {
		t.Fatalf("the page lists %d grants: %v", len(keys), keys)
	}
	for _, key := range keys {
		if !slices.Contains(permissionKeys(), key) {
			t.Errorf("the staff page offers %q and the engine refuses it", key)
		}
	}
	if len(keys) != len(permissionKeys()) {
		t.Errorf("the page offers %v, the engine knows %v", keys, permissionKeys())
	}
}
