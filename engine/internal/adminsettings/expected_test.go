package adminsettings

import (
	"encoding/json"
	"testing"
)

// picked is the named fields of a JSON answer, or of its first item, as the admin page sends them back in expected.
func picked(t *testing.T, answer string, keys ...string) string {
	t.Helper()
	var all map[string]json.RawMessage
	if err := json.Unmarshal([]byte(answer), &all); err != nil {
		t.Fatal(err)
	}
	if items := all["items"]; items != nil {
		var list []map[string]json.RawMessage
		if err := json.Unmarshal(items, &list); err != nil || len(list) != 1 {
			t.Fatalf("%d items, %v", len(list), err)
		}
		all = list[0]
	}
	out := map[string]json.RawMessage{}
	for _, k := range keys {
		if out[k] = all[k]; out[k] == nil {
			t.Fatalf("no %s in %s", k, answer)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A save over somebody else's is refused and leaves theirs; one over what the editor loaded goes through (#647).
func TestASaveDoesNotUndoSomebodyElses(t *testing.T) {
	x := newShop(t, "settings-loaded", `{"storefrontUrl":"https://a.example"}`)
	method := x.texts(`insert into shipping_method (store_id, code, name, calculator) values ($store, 'std', 'Standard', '{"min": 5, "flat": 100, "countries": ["US", "CA"]}') returning id::text`)[0]
	zone := x.texts("insert into tax_zone (store_id, name, countries, rate) values ($store, 'Home', '{US,CA}', 725) returning id::text")[0]
	for _, c := range []struct {
		name, get, path, mine, theirs, state string
		keys                                 []string
	}{
		{"shipping method", "shipping-methods", "shipping-methods/" + method, `"name":"Mine"`, `"calculator":{"flat":200}`,
			"select name || calculator::text from shipping_method where store_id = $store", []string{"name", "code", "calculator", "enabled"}},
		{"tax zone", "tax-zones", "tax-zones/" + zone, `"name":"Mine"`, `"countries":["US"]`,
			"select name || countries::text from tax_zone where store_id = $store", []string{"name", "countries", "rate", "priority", "enabled"}},
		{"store", "settings/store", "settings/store", `"name":"Mine"`, `"storefrontUrl":"https://b.example"`,
			"select name || (config->>'storefrontUrl') from store where id = $store", []string{"name", "currency", "taxRate", "taxInclusive", "shippingTaxable", "storefrontUrl"}},
		{"order numbers", "settings/order-numbering", "settings/order-numbering", `"prefix":"M"`, `"suffix":"T"`,
			"select prefix || suffix from order_number_sequence where store_id = $store", []string{"prefix", "suffix", "minDigits"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x.t = t
			get, path := "/v1/admin/"+c.get, "/v1/admin/"+c.path
			loaded := picked(t, x.want(200, "", "GET", get, ""), c.keys...)
			x.want(200, "", "PATCH", path, "{"+c.mine+`,"expected":`+loaded+"}")
			loaded = picked(t, x.want(200, "", "GET", get, ""), c.keys...)
			x.want(200, "", "PATCH", path, "{"+c.theirs+"}") // a client that loads nothing is not checked
			before := x.texts(c.state)[0]
			x.want(409, "CHANGED_SINCE_OPENED", "PATCH", path, "{"+c.mine+`,"expected":`+loaded+"}")
			if after := x.texts(c.state)[0]; after != before {
				t.Errorf("a refused save left %s, was %s", after, before)
			}
			x.want(400, "expected.nope", "PATCH", path, "{"+c.mine+`,"expected":{"nope":1}}`)
		})
	}
	if rows := x.texts("select entity || data::text from audit_log where store_id = $store and data::text like '%expected%'"); len(rows) > 0 {
		t.Errorf("the log holds what the editor loaded: %s", rows)
	}
}
