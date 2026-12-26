package marketing

import (
	"encoding/json"
	"testing"
)

// A save over somebody else's is refused and leaves theirs; one over what the editor loaded goes through (#647).
func TestASaveDoesNotUndoSomebodyElses(t *testing.T) {
	x := newShop(t, "marketing-expected", "{}")
	id := x.texts(`insert into promotion (store_id, code, type, value, conditions, starts_at) values ($store, 'TEN', 'percentage', 10, '[{"code":"min_subtotal","args":{"cents":500}}]', '2026-01-02T03:04:05.678Z') returning id::text`)[0]
	path := "/v1/admin/discounts/" + id
	loaded := func() string {
		var all map[string]json.RawMessage
		if err := json.Unmarshal([]byte(x.want(200, "TEN", "GET", path, "")), &all); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"id", "usedCount", "usage"} {
			delete(all, k)
		}
		b, _ := json.Marshal(all)
		return string(b)
	}
	x.want(200, id, "PATCH", path, `{"value":11,"expected":`+loaded()+"}")
	mine := `{"value":12,"expected":` + loaded() + "}"
	x.want(200, id, "PATCH", path, `{"endsAt":"2027-01-01T00:00:00Z"}`)
	x.want(409, "CHANGED_SINCE_OPENED", "PATCH", path, mine)
	if got := x.texts("select value || ' ' || (ends_at is not null) from promotion where store_id = $store")[0]; got != "11 true" {
		t.Errorf("a refused save left %q", got)
	}

	const program = "/v1/admin/loyalty/settings"
	const settings = `"enabled":true,"earnRatePerDollar":%,"pointsPerDollarOff":100,"minRedeemPoints":0,"maxRedeemPercentOfSubtotal":null,"expiryDays":null`
	with := func(rate, more string) string {
		return "{" + settings[:len(`"enabled":true,"earnRatePerDollar":`)] + rate + settings[len(`"enabled":true,"earnRatePerDollar":%`):] + more + "}"
	}
	first := x.want(200, "earnRatePerDollar", "GET", program, "")
	x.want(200, `"earnRatePerDollar":2`, "PUT", program, with("2", `,"expected":`+first))
	x.want(409, "CHANGED_SINCE_OPENED", "PUT", program, with("3", `,"expected":`+first))
	if got := x.texts("select config->'loyalty'->>'earnRatePerDollar' || (config->'loyalty' ? 'expected') from store where id = $store")[0]; got != "2false" {
		t.Errorf("a refused save left %q", got)
	}
}
