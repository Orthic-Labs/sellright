package adminsystem

import (
	"fmt"
	"strings"
	"testing"
)

// A device token is registered in one store at a time: registering it in another moves it.
func TestDeviceTokenMovesBetweenStores(t *testing.T) {
	f := fixtureFor(t, "06")
	second := "ada00001-0000-4000-8000-000000000602"
	f.exec(fmt.Sprintf(`INSERT INTO store (id, slug, name, currency, config) VALUES ('%s', 'safety-06-second', 'Second', 'USD', '{}') ON CONFLICT DO NOTHING`, second))
	f.exec(fmt.Sprintf(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('%s', '%s', 'owner')`, f.plainID, second))
	token := strings.Repeat("d", 40)
	for _, slug := range []string{"safety-06", "safety-06-second", "safety-06", "safety-06-second"} {
		if rec := f.do("POST", "/v1/admin/devices", `{"token":"`+token+`"}`, f.plainID, "X-Store-Slug", slug); rec.Code != 200 {
			t.Fatalf("%s: %d %s", slug, rec.Code, rec.Body)
		}
	}
	if got := f.texts(fmt.Sprintf(`SELECT store_id::text FROM admin_device_token WHERE token = '%s'`, token)); len(got) != 1 || got[0] != second {
		t.Fatalf("the token is in %v", got)
	}
}

// A spent step-up budget answers 429 and says, in Retry-After, the seconds its message names.
func TestStepUpLimitSaysWhenToComeBack(t *testing.T) {
	f := fixtureFor(t, "07")
	for range 40 {
		rec := f.do("POST", "/v1/admin/step-up", `{"password":"not the password"}`, f.plainID)
		if rec.Code != 429 {
			continue
		}
		after := rec.Header().Get("Retry-After")
		if after == "" || !strings.Contains(rec.Body.String(), "try again in "+after+"s") || !strings.Contains(rec.Body.String(), `"code":"RATE_LIMITED"`) {
			t.Fatalf("Retry-After %q, answer %s", after, rec.Body)
		}
		return
	}
	t.Fatal("the budget was never spent")
}
