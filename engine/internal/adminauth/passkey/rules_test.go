package passkey

import (
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A spent budget answers 429 and says, in Retry-After, the seconds its message names.
func TestRateLimitSaysWhenToComeBack(t *testing.T) {
	w := seed(t, true, false, false)
	for range 100 {
		rec := w.do("POST", "/v1/admin/passkeys/login/options", map[string]any{}, "", false)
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

// With passkeys off the review route does not exist, for a signed-in person too.
func TestPasskeyReviewRouteFollowsTheSwitch(t *testing.T) {
	w := seed(t, true, true, false)
	db := testdb.Open(t, "4")
	for enabled, missing := range map[bool]bool{true: false, false: true} {
		w.fx = openWith(t, db, enabled, nil)
		rec := w.do("POST", "/v1/admin/passkeys/review", map[string]any{"keep": []string{}, "password": "x"}, "", true)
		if (rec.Code == 404) != missing {
			t.Errorf("enabled %v: %d %s", enabled, rec.Code, rec.Body)
		}
	}
}
