package demo

// interactiveBody bounds what a visitor may send. Every branch and its order follow interactive-policy.mjs, including
// where the original's RegExp.test accepts a value that is not a string.

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

var (
	demoSKU       = re(`^DEMO-[A-Z-]+$`)
	cartToken     = re(`^[a-f0-9-]{36}$`)
	country2      = re(`^[A-Z]{2}$`)
	anyCountry    = re(`^[A-Za-z]{2}$`)
	uuidOnly      = re(`^` + uuidPat + `$`)
	isoShape      = re(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9]{2}:[0-9]{2})$`)
	blogSlug      = re(`^[a-zA-Z0-9-]{1,100}$`)
	revisionShape = re(`^[a-f0-9]{64}$`)
	quoteHash     = re(`^[0-9a-f]{64}$`)
	editKey       = re(`^[A-Za-z0-9_.:-]+$`)
	variantPath   = re(`^/v1/admin/products/[^/]+/variants$`)
	removablePath = re(`^/v1/admin/(products|variants|promotions)/[^/]+$`)
)

// only says that v is an object with no other keys than these.
func only(v any, keys ...string) bool {
	o, ok := v.(*object)
	if !ok {
		return false
	}
	for _, k := range o.keys {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}

func text(v any, max int) bool {
	if loose(v) {
		return true
	}
	s, ok := v.(string)
	return ok && jsnum.Len(s) <= max && !strings.ContainsAny(s, "<>")
}

func isUUID(v any) bool {
	s, ok := v.(string)
	return ok && uuidOnly.MatchString(s)
}

func integer(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok && !math.IsInf(n, 0) && n == math.Trunc(n)
}

func within(v any, lo, hi float64) bool {
	n, ok := integer(v)
	return ok && n >= lo && n <= hi
}

func optInt(v any, lo, hi float64) bool { return loose(v) || within(v, lo, hi) }

func isBool(v any) bool { _, ok := v.(bool); return ok }

func optBool(v any) bool { return loose(v) || isBool(v) }

func nonEmpty(v any, max int) bool {
	s, ok := v.(string)
	return ok && jsnum.Trim(s) != "" && text(v, max)
}

func oneOf(v any, values ...string) bool {
	s, ok := v.(string)
	return ok && slices.Contains(values, s)
}

func list(v any, min, max int, each func(any) bool) bool {
	l, ok := v.([]any)
	if !ok || len(l) < min || len(l) > max {
		return false
	}
	for _, x := range l {
		if !each(x) {
			return false
		}
	}
	return true
}

func missing(v any) bool { _, ok := v.(absent); return ok }

func optCoupons(v any) bool {
	return missing(v) || list(v, 0, 12, func(c any) bool { return nonEmpty(c, 32) })
}

func optPoints(v any) bool { return missing(v) || within(v, 0, 1000000) }

func matches(v any, shape interface{ MatchString(string) bool }) bool {
	return shape.MatchString(jsString(v))
}

func stringMatches(v any, shape interface{ MatchString(string) bool }) bool {
	s, ok := v.(string)
	return ok && shape.MatchString(s)
}

func cartQuoteContext(b any) bool {
	c, m, p := get(b, "shipCountry"), get(b, "shippingMethodCode"), get(b, "pricingIntent")
	return (missing(c) || stringMatches(c, country2)) && (missing(m) || oneOf(m, "standard", "express")) &&
		(missing(p) || oneOf(p, "preview", "checkout")) && optPoints(get(b, "redeemPoints"))
}

// iso follows the shape and Date.parse: V8 takes hours to 24 and minutes and seconds to 59, any day up to 31.
func iso(v any) bool {
	if loose(v) {
		return true
	}
	s, ok := v.(string)
	return ok && jsnum.Len(s) <= 40 && isoShape.MatchString(s) && parsesAsDate(s)
}

var isoParts = re(`^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2})(?::([0-9]{2})(?:\.[0-9]+)?)?(?:Z|[+-]([0-9]{2}):([0-9]{2}))$`)

func parsesAsDate(s string) bool {
	m := isoParts.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	n := func(i int) int { v, _ := jsnum.Number(m[i]); return int(v) }
	month, day, hour, minute, sec := n(2), n(3), n(4), n(5), n(6)
	if month < 1 || month > 12 || day < 1 || day > 31 || minute > 59 || sec > 59 || n(7) > 23 || n(8) > 59 {
		return false
	}
	if hour == 24 {
		return minute == 0 && sec == 0 && !strings.ContainsFunc(afterDot(s), func(r rune) bool { return r >= '1' && r <= '9' })
	}
	return hour < 24
}

func afterDot(s string) string {
	_, rest, ok := strings.Cut(s, ".")
	if !ok {
		return ""
	}
	end := strings.IndexAny(rest, "Z+-")
	return rest[:end]
}

// expiry reads the ISO time the demo writes itself.
func expiry(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

func settingsBody(b any) bool {
	if !only(b, "enabled", "earnRatePerDollar", "pointsPerDollarOff", "minRedeemPoints", "maxRedeemPercentOfSubtotal", "expiryDays", "reviewBonusPoints", "reviewBonusVerifiedOnly", "signupBonusPoints", "signupBonusSince", "firstOrderBonusPoints", "birthdayBonusPoints", "productMultipliers") {
		return false
	}
	g := func(k string) any { return get(b, k) }
	for _, k := range []string{"reviewBonusPoints", "signupBonusPoints", "firstOrderBonusPoints", "birthdayBonusPoints"} {
		if !optInt(g(k), 0, 10000) {
			return false
		}
	}
	return isBool(g("enabled")) && optBool(g("reviewBonusVerifiedOnly")) && optInt(g("earnRatePerDollar"), 0, 100) && optInt(g("pointsPerDollarOff"), 1, 10000) &&
		optInt(g("minRedeemPoints"), 0, 1000000) && optInt(g("maxRedeemPercentOfSubtotal"), 1, 100) && optInt(g("expiryDays"), 1, 3650) && iso(g("signupBonusSince")) &&
		(loose(g("productMultipliers")) || list(g("productMultipliers"), 0, 20, func(m any) bool {
			x, ok := get(m, "multiplier").(float64)
			return only(m, "productId", "multiplier") && isUUID(get(m, "productId")) && ok && x >= 1 && x <= 100
		}))
}

func addressBody(a any) bool {
	g := func(k string) any { return get(a, k) }
	return only(a, "fullName", "line1", "line2", "city", "province", "postalCode", "country", "phone") && nonEmpty(g("line1"), 200) && nonEmpty(g("city"), 120) &&
		stringMatches(g("country"), anyCountry) && text(g("fullName"), 200) && text(g("line2"), 200) && text(g("province"), 120) && text(g("postalCode"), 40) && text(g("phone"), 60)
}

func sku(v any) bool { return stringMatches(v, demoSKU) }

func editOp(o any) bool {
	g := func(k string) any { return get(o, k) }
	op, _ := g("op").(string)
	switch op {
	case "set_quantity":
		return only(o, "op", "lineId", "quantity") && isUUID(g("lineId")) && within(g("quantity"), 0, 1000)
	case "remove_line":
		return only(o, "op", "lineId") && isUUID(g("lineId"))
	case "swap_variant":
		return only(o, "op", "lineId", "sku", "quantity") && isUUID(g("lineId")) && sku(g("sku")) && optInt(g("quantity"), 1, 1000)
	case "add_item":
		return only(o, "op", "sku", "quantity", "unitPrice") && sku(g("sku")) && within(g("quantity"), 1, 1000) && optInt(g("unitPrice"), 0, 100000)
	case "apply_coupon":
		return only(o, "op", "code") && nonEmpty(g("code"), 32)
	case "remove_coupon", "remove_shipping":
		return only(o, "op")
	case "set_shipping_method":
		return only(o, "op", "code") && nonEmpty(g("code"), 32)
	case "set_shipping_amount":
		return only(o, "op", "amount") && within(g("amount"), 0, 100000)
	case "add_adjustment":
		return only(o, "op", "label", "amount") && nonEmpty(g("label"), 120) && within(g("amount"), -100000, 100000) && g("amount") != 0.0
	case "remove_adjustment":
		return only(o, "op", "adjustmentId") && isUUID(g("adjustmentId"))
	case "set_address":
		return only(o, "op", "kind", "address", "saveToAddressBook") && oneOf(g("kind"), "shipping", "billing") && addressBody(g("address")) && optBool(g("saveToAddressBook"))
	}
	return false
}

// settlement allows only what calls no gateway and sends no mail.
func settlementBody(s any) bool {
	if loose(s) {
		return true
	}
	g := func(k string) any { return get(s, k) }
	switch {
	case oneOf(g("type"), "leave_due", "leave_credit"):
		return only(s, "type")
	case g("type") == "record_payment":
		return only(s, "type", "method", "reference", "amount") && oneOf(g("method"), "cash", "zelle", "check", "card_phone", "other") &&
			text(g("reference"), 200) && optInt(g("amount"), 1, 10000000)
	}
	return false
}

func blogBody(b any, patch bool) bool {
	keys := []string{"title", "slug", "excerpt", "body", "authorName", "tags", "isPublished", "publishDate", "seoTitle", "seoDescription", "featuredAssetId"}
	if patch {
		keys = append(keys, "id", "expectedRevision")
	}
	if !only(b, keys...) {
		return false
	}
	g := func(k string) any { return get(b, k) }
	title := nonEmpty(g("title"), 200) || patch && loose(g("title"))
	html := loose(g("body"))
	if s, ok := g("body").(string); ok {
		html = jsnum.Len(s) <= 8000
	}
	return title && (loose(g("slug")) || stringMatches(g("slug"), blogSlug)) && text(g("excerpt"), 500) && text(g("authorName"), 100) && text(g("seoTitle"), 200) &&
		text(g("seoDescription"), 500) && html && (loose(g("tags")) || list(g("tags"), 0, 10, func(t any) bool { return text(t, 32) })) && optBool(g("isPublished")) &&
		iso(g("publishDate")) && loose(g("featuredAssetId")) && (loose(g("id")) || isUUID(g("id"))) &&
		(loose(g("expectedRevision")) || stringMatches(g("expectedRevision"), revisionShape))
}

func short(v any) bool { return loose(v) || jsnum.Len(string(stringify(v))) <= 1000 }

func jsonObject(v any) bool {
	_, ok := v.(*object)
	return loose(v) || ok && short(v)
}

func demoLine(min float64, skuOK func(any) bool) func(any) bool {
	return func(l any) bool {
		return only(l, "sku", "quantity") && skuOK(get(l, "sku")) && within(get(l, "quantity"), min, 10)
	}
}

func interactiveBody(path string, body any) bool {
	g := func(k string) any { return get(body, k) }
	coercedSKU := func(v any) bool { return matches(v, demoSKU) }
	optInteger := func(v any, lo, hi float64) bool { return loose(v) || within(v, lo, hi) }
	switch {
	case path == "/v1/admin/collections/reorder":
		return only(body, "collectionIds") && list(g("collectionIds"), 1, 50, isUUID)
	case pictureOrder.MatchString(path):
		return only(body, "assetIds") && list(g("assetIds"), 1, 50, isUUID)
	case collectionOne.MatchString(path):
		return only(body, "name", "description", "parentId", "published", "imageAssetId") && text(g("name"), 160) && text(g("description"), 2000) && optBool(g("published")) &&
			(loose(g("parentId")) || isUUID(g("parentId"))) && (loose(g("imageAssetId")) || isUUID(g("imageAssetId")))
	case path == "/v1/admin/loyalty/settings":
		return settingsBody(body)
	case path == "/v1/admin/reviews-settings":
		if !only(body, "enabled", "allowGuests", "autoApprove", "requirePurchase") {
			return false
		}
		for _, v := range body.(*object).m {
			if !isBool(v) {
				return false
			}
		}
		return true
	case reviewDecide.MatchString(path):
		return only(body)
	case reviewReply.MatchString(path):
		reply := g("reply")
		_, isString := reply.(string)
		return only(body, "reply") && !missing(reply) && (reply == nil || isString && text(reply, 2000))
	case orderEdits.MatchString(path) && strings.HasSuffix(path, "/preview"):
		return only(body, "ops") && list(g("ops"), 0, 30, editOp)
	case orderEdits.MatchString(path):
		key, _ := g("idempotencyKey").(string)
		return only(body, "ops", "expectedGrandTotal", "expectedBalance", "previewAcceptanceHash", "idempotencyKey", "settlement", "notifyCustomer", "reason") && list(g("ops"), 1, 30, editOp) &&
			within(g("expectedGrandTotal"), 0, 10000000) && optInt(g("expectedBalance"), -10000000, 10000000) &&
			(missing(g("previewAcceptanceHash")) || stringMatches(g("previewAcceptanceHash"), quoteHash)) && len(key) >= 1 && len(key) <= 100 && editKey.MatchString(key) &&
			settlementBody(g("settlement")) && optBool(g("notifyCustomer")) && text(g("reason"), 1000)
	case orderAddress.MatchString(path):
		return only(body, "kind", "address", "saveToAddressBook", "reason") && oneOf(g("kind"), "shipping", "billing") && addressBody(g("address")) &&
			optBool(g("saveToAddressBook")) && text(g("reason"), 1000)
	case path == "/v1/admin/blog":
		return blogBody(body, false)
	case blogOne.MatchString(path):
		return blogBody(body, true)
	case path == "/v1/shop/cart/estimate":
		return only(body, "cartToken", "shippingMethodCode", "couponCode") && matches(g("cartToken"), cartToken) && oneOf(g("shippingMethodCode"), "standard", "express") &&
			text(g("couponCode"), 32)
	case path == "/v1/shop/shipping-methods":
		return only(body, "country", "items", "couponCode", "couponCodes", "redeemPoints") && stringMatches(g("country"), country2) && text(g("couponCode"), 32) &&
			optCoupons(g("couponCodes")) && optPoints(g("redeemPoints")) && list(g("items"), 1, 12, demoLine(1, coercedSKU))
	case path == "/v1/admin/products":
		return only(body, "name", "slug", "description", "status") && text(g("name"), 160) && text(g("slug"), 100) && text(g("description"), 2000)
	case variantPath.MatchString(path):
		return only(body, "sku", "name", "price", "onHand") && coercedSKU(g("sku")) && text(g("name"), 160) && within(g("price"), 0, 100000) && within(g("onHand"), 0, 1000)
	case only(body) && removablePath.MatchString(path):
		return true
	case strings.HasPrefix(path, "/v1/shop/cart"):
		if !only(body, "items", "lines", "expectedRevision", "couponCode", "couponCodes", "shipCountry", "shippingMethodCode", "pricingIntent", "redeemPoints") ||
			!text(g("couponCode"), 32) || !optCoupons(g("couponCodes")) || !cartQuoteContext(body) {
			return false
		}
		for _, l := range []any{g("items"), g("lines")} {
			if !loose(l) && !list(l, 0, 12, demoLine(0, coercedSKU)) {
				return false
			}
		}
		return true
	// Whatever identity a checkout carries is replaced before the engine sees it (checkoutBody); it only stays bounded.
	case path == "/v1/shop/checkout":
		backorder, hash := g("backorderSkus"), g("acceptedQuoteHash")
		return only(body, "cartToken", "expectedRevision", "shippingMethodCode", "couponCode", "couponCodes", "acceptedQuoteHash", "redeemPoints", "shipping", "email", "shippingAddress", "billingAddress", "giftCardCode", "items", "backorderSkus") &&
			(missing(backorder) || list(backorder, 0, 12, sku)) && optCoupons(g("couponCodes")) && optPoints(g("redeemPoints")) &&
			(missing(hash) || stringMatches(hash, quoteHash)) && matches(g("cartToken"), cartToken) && within(g("expectedRevision"), 0, math.MaxFloat64) &&
			oneOf(g("shippingMethodCode"), "standard", "express") && text(g("couponCode"), 32) && optInteger(g("shipping"), 0, 100000) && text(g("email"), 254) &&
			text(g("giftCardCode"), 32) && jsonObject(g("shippingAddress")) && jsonObject(g("billingAddress")) &&
			(loose(g("items")) || list(g("items"), 0, 12, demoLine(0, func(v any) bool { s, ok := v.(string); return ok && jsnum.Len(s) <= 64 })))
	case strings.Contains(path, "/products/"):
		return only(body, "name", "description", "status", "vendor", "productType", "tags", "seoTitle", "seoDescription", "metafields", "featuredAssetId") &&
			text(g("name"), 160) && text(g("description"), 2000) && text(g("vendor"), 160) && text(g("productType"), 160) && text(g("seoTitle"), 160) && text(g("seoDescription"), 500) &&
			(loose(g("tags")) || list(g("tags"), 0, 12, func(t any) bool { return text(t, 32) })) && (loose(g("status")) || oneOf(g("status"), "active", "draft")) &&
			loose(g("featuredAssetId")) && short(g("metafields"))
	case strings.HasSuffix(path, "/incoming"):
		return only(body, "incoming", "backorderLabel", "expectedIncoming") && within(g("incoming"), 0, 1000) && text(g("backorderLabel"), 120) && optInt(g("expectedIncoming"), 0, 1000)
	case strings.HasSuffix(path, "/stock/receive"):
		return only(body, "quantity") && within(g("quantity"), 1, 1000)
	case strings.HasSuffix(path, "/stock"):
		return only(body, "onHand", "expectedOnHand") && within(g("onHand"), 0, 1000) && optInt(g("expectedOnHand"), 0, 100000)
	case strings.Contains(path, "/variants/"):
		for _, k := range []string{"price", "compareAtPrice", "salePrice", "preOrderPrice", "weightG"} {
			if !optInt(g(k), 0, 100000) {
				return false
			}
		}
		return only(body, "price", "compareAtPrice", "salePrice", "preOrderPrice", "isPreOrder", "shipDate", "archived", "enabled", "name", "sku", "fulfillmentType", "weightG", "backorderLabel") &&
			text(g("backorderLabel"), 120) && text(g("name"), 160) && (loose(g("sku")) || coercedSKU(g("sku"))) && (loose(g("fulfillmentType")) || g("fulfillmentType") == "physical")
	case strings.Contains(path, "/promotions"):
		return only(body, "code", "type", "value", "conditions", "startsAt", "endsAt", "usageLimit", "perCustomerUsageLimit", "priority", "exclusionGroup", "enabled") &&
			text(g("code"), 32) && optInt(g("value"), 0, 10000) && short(g("conditions"))
	case strings.HasSuffix(path, "/refund"):
		amount, ok := integer(g("amount"))
		return only(body, "amount", "restock", "idempotencyKey", "reason") && (loose(g("amount")) || ok && amount > 0) && text(g("reason"), 500) && text(g("idempotencyKey"), 100)
	case strings.HasSuffix(path, "/fulfill"):
		lines, isList := g("lines").([]any)
		return only(body, "state", "trackingCode", "carrier", "lines") && oneOf(g("state"), "Shipped", "Delivered") && text(g("trackingCode"), 160) && text(g("carrier"), 160) &&
			(loose(g("lines")) || isList && len(lines) <= 12)
	}
	return strings.HasSuffix(path, "/cancel") && only(body)
}

// syntheticAddress is the only address a demo order ever has.
func syntheticAddress() *object {
	return newObject("fullName", "Alex Morgan", "line1", "1 Demo Avenue", "city", "Sample City", "province", "CA", "postalCode", "90001", "country", "US")
}

// checkoutBody replaces every identity field with the synthetic one before the engine sees the checkout.
func checkoutBody(body *object, lines []any) *object {
	out := body.clone()
	out.set("items", cartItems(lines))
	out.set("email", "sample0@demo.invalid")
	out.set("shippingAddress", syntheticAddress())
	out.set("billingAddress", syntheticAddress())
	return out
}

func cartItems(lines []any) []any {
	items := make([]any, len(lines))
	for i, l := range lines {
		items[i] = newObject("sku", get(l, "sku"), "quantity", get(l, "quantity"))
	}
	return items
}
