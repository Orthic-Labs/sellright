package adminsettings

import "testing"

func TestASocialAccountIsAWebAddress(t *testing.T) {
	const identity = "/v1/admin/settings/identity"
	x := newShop(t, "social", "{}")
	for _, bad := range []string{"javascript:alert(1)", "data:text/html,x", "//example.com/shop", "@shop", " https://example.com/shop"} {
		x.want(400, "social", "PATCH", identity, `{"social":{"instagram":"`+bad+`"}}`)
	}
	x.want(200, "", "PATCH", identity, `{"social":{"instagram":"https://www.instagram.com/shop","facebook":"","youtube":"HTTP://youtube.com/@shop"}}`)
	x.want(200, `"instagram":"https://www.instagram.com/shop"`, "GET", identity, "")
}
