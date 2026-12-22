package cart

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// The shop API answers a malformed request with the schema library's own issue list, and storefronts read it. This file
// produces those bytes: the checks, their order and their texts are the library's.

// invalidError is the 400 body of a request that fails its schema.
type invalidError struct{ issues []json.RawMessage }

func (*invalidError) Error() string { return "invalid request" }

func (e *invalidError) write(w http.ResponseWriter) error {
	list, err := jsonx.Marshal(e.issues)
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := json.Indent(&text, list, "", "  "); err != nil {
		return err
	}
	type body struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	return httpx.WriteJSON(w, http.StatusBadRequest, struct {
		Success bool `json:"success"`
		Error   body `json:"error"`
	}{false, body{"ZodError", text.String()}})
}

// object is a decoded JSON object that remembers the order of its keys.
type object struct {
	keys   []string
	fields map[string]any
}

// checker collects issues. A method returns ok false when the value cannot be used.
type checker struct{ issues []json.RawMessage }

type pair struct {
	key   string
	value any
}

func (c *checker) add(pairs ...pair) {
	b := []byte{'{'}
	for i, p := range pairs {
		if i > 0 {
			b = append(b, ',')
		}
		k, _ := jsonx.Marshal(p.key)
		v, _ := jsonx.Marshal(p.value) // strings, integers and lists of them always encode
		b = append(append(append(b, k...), ':'), v...)
	}
	c.issues = append(c.issues, append(b, '}'))
}

func (c *checker) err() error {
	if len(c.issues) == 0 {
		return nil
	}
	return &invalidError{c.issues}
}

type missing struct{}

func typeName(v any) string {
	switch x := v.(type) {
	case missing:
		return "undefined"
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any, []string:
		return "array"
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
		return "number"
	}
	return "object"
}

func at(path []any, next any) []any { return append(slices.Clone(path), next) }

func (c *checker) wrongType(expected string, v any, path []any) {
	pairs := []pair{{"expected", expected}, {"code", "invalid_type"}}
	name := typeName(v)
	if f, ok := v.(float64); ok && (math.IsNaN(f) || math.IsInf(f, 0)) {
		pairs = append(pairs, pair{"received", name})
	}
	c.add(append(pairs, pair{"path", path}, pair{"message", "Invalid input: expected " + expected + ", received " + name})...)
}

func (c *checker) size(small bool, origin, unit string, limit int64, path []any) {
	code, bound, sign, word := "too_big", "maximum", "<=", "Too big: expected "
	if small {
		code, bound, sign, word = "too_small", "minimum", ">=", "Too small: expected "
	}
	verb := " to be "
	if unit != "" {
		verb, unit = " to have ", " "+unit
	}
	c.add(pair{"origin", origin}, pair{"code", code}, pair{bound, limit}, pair{"inclusive", true}, pair{"path", path},
		pair{"message", word + origin + verb + sign + strconv.FormatInt(limit, 10) + unit})
}

func (c *checker) object(v any, path []any) (*object, bool) {
	o, ok := v.(*object)
	if !ok {
		c.wrongType("object", v, path)
	}
	return o, ok
}

func (o *object) get(key string) any {
	if v, ok := o.fields[key]; ok {
		return v
	}
	return missing{}
}

type format struct {
	name, pattern, message string
	re                     *regexp.Regexp
}

func pattern(source string) *format {
	return &format{"regex", "/" + source + "/", "Invalid string: must match pattern /" + source + "/", regexp.MustCompile(strings.ReplaceAll(source, `\d`, `[0-9]`))}
}

const (
	emailSource = `^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`
	uuidSource  = `^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`
)

var (
	emailFormat    = &format{"email", "/" + emailSource + "/", "Invalid email address", regexp.MustCompile(emailSource)}
	uuidFormat     = &format{"uuid", "/" + uuidSource + "/", "Invalid UUID", regexp.MustCompile(uuidSource)}
	variantFormat  = pattern(`^\d{1,20}$`)
	upperCountry   = pattern(`^[A-Z]{2}$`)
	anyCaseCountry = pattern(`^[A-Za-z]{2}$`)
)

// length checks whatever has a length, as the library does: a list sent for a string is told both its type and its size.
// A negative bound is none.
func (c *checker) length(v any, path []any, lo, hi int64) bool {
	var n float64
	origin, unit := "", ""
	switch x := v.(type) {
	case string:
		n, origin, unit = float64(utf8.RuneCountInString(x)), "string", "characters" // the library counts characters, not UTF-16 units
	case []any:
		n, origin, unit = float64(len(x)), "array", "items"
	case *object:
		if x.get("length") == (missing{}) {
			return true
		}
		n, origin = lengthNumber(x.get("length")), "unknown"
	default:
		return true
	}
	ok := true
	if lo >= 0 && !(n >= float64(lo)) { // NaN is neither
		c.size(true, origin, unit, lo, path)
		ok = false
	}
	if hi >= 0 && !(n <= float64(hi)) {
		c.size(false, origin, unit, hi, path)
		ok = false
	}
	return ok
}

// lengthNumber is the number JavaScript compares when a field named "length" holds v.
func lengthNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		return x
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		if n, ok := jsnum.Number(x); ok {
			return n
		}
	case []any: // a list compares as its joined text
		switch len(x) {
		case 0:
			return 0
		case 1:
			if _, isFlag := x[0].(bool); !isFlag {
				return lengthNumber(x[0])
			}
		}
	}
	return math.NaN()
}

// text checks a required string. A negative bound is none.
func (c *checker) text(v any, path []any, lo, hi int64, f *format) (string, bool) {
	s, ok := v.(string)
	if !ok {
		c.wrongType("string", v, path)
		c.length(v, path, lo, hi)
		return "", false
	}
	ok = c.length(v, path, lo, hi)
	if f != nil && !f.re.MatchString(s) {
		c.add(pair{"origin", "string"}, pair{"code", "invalid_format"}, pair{"format", f.name}, pair{"pattern", f.pattern}, pair{"path", path}, pair{"message", f.message})
		ok = false
	}
	return s, ok
}

func (c *checker) optionalText(v any, path []any, lo, hi int64, f *format) *string {
	if v == (missing{}) {
		return nil
	}
	s, ok := c.text(v, path, lo, hi, f)
	if !ok {
		return nil
	}
	return &s
}

const unbounded = math.MinInt64

func (c *checker) integer(v any, path []any, lo, hi int64) (int64, bool) {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		c.wrongType("number", v, path)
		return 0, false
	}
	if f != math.Trunc(f) {
		c.add(pair{"expected", "int"}, pair{"format", "safeint"}, pair{"code", "invalid_type"}, pair{"path", path}, pair{"message", "Invalid input: expected int, received number"})
		return 0, false
	}
	const note = "Integers must be within the safe integer range."
	if f > jsnum.MaxSafeInteger {
		c.add(pair{"code", "too_big"}, pair{"maximum", int64(jsnum.MaxSafeInteger)}, pair{"note", note}, pair{"origin", "int"}, pair{"inclusive", true}, pair{"path", path},
			pair{"message", "Too big: expected int to be <=9007199254740991"})
		ok = false
	} else if f < -jsnum.MaxSafeInteger {
		c.add(pair{"code", "too_small"}, pair{"minimum", int64(-jsnum.MaxSafeInteger)}, pair{"note", note}, pair{"origin", "int"}, pair{"inclusive", true}, pair{"path", path},
			pair{"message", "Too small: expected int to be >=-9007199254740991"})
		ok = false
	}
	if lo != unbounded && f < float64(lo) {
		c.size(true, "number", "", lo, path)
		ok = false
	}
	if hi != unbounded && f > float64(hi) {
		c.size(false, "number", "", hi, path)
		ok = false
	}
	if !ok {
		return 0, false
	}
	return int64(f), true
}

func (c *checker) optionalInteger(v any, path []any, lo, hi int64) *int64 {
	if v == (missing{}) {
		return nil
	}
	n, ok := c.integer(v, path, lo, hi)
	if !ok {
		return nil
	}
	return &n
}

// list checks an array and its length. Its elements are looked at only when the length is right.
func (c *checker) list(v any, path []any, lo, hi int64) ([]any, bool) {
	a, ok := v.([]any)
	if !ok {
		c.wrongType("array", v, path)
		c.length(v, path, lo, hi)
		return nil, false
	}
	return a, c.length(v, path, lo, hi)
}

func (c *checker) choice(v any, path []any, values ...string) string {
	if v == (missing{}) {
		return ""
	}
	if s, ok := v.(string); ok && slices.Contains(values, s) {
		return s
	}
	c.add(pair{"code", "invalid_value"}, pair{"values", values}, pair{"path", path}, pair{"message", `Invalid option: expected one of "` + strings.Join(values, `"|"`) + `"`})
	return ""
}

const (
	maxCouponCode            = 255
	maxCouponCodesPerRequest = 20
)

// couponCode adds the pricing stack's own bound, which is in UTF-16 units.
func (c *checker) couponCode(v any, path []any, lo int64) (string, bool) {
	s, ok := c.text(v, path, lo, maxCouponCode, nil)
	if ok && jsnum.Len(s) > maxCouponCode {
		c.add(pair{"code", "custom"}, pair{"path", path}, pair{"message", "coupon code is too long"})
		ok = false
	}
	return s, ok
}

// singleCoupon is nil when the field is absent.
func (c *checker) singleCoupon(v any) *string {
	if v == (missing{}) {
		return nil
	}
	s, ok := c.couponCode(v, []any{"couponCode"}, -1)
	if !ok {
		return nil
	}
	return &s
}

// couponCodes returns nil when the field is absent. perRequest applies the stricter bound of request input.
func (c *checker) couponCodes(v any, path []any, perRequest bool) []string {
	if v == (missing{}) {
		return nil
	}
	list, ok := c.list(v, path, -1, 100)
	if !ok {
		return nil
	}
	out := []string{}
	for i, x := range list {
		s, good := c.couponCode(x, at(path, i), 1)
		ok = ok && good
		out = append(out, s)
	}
	if ok && perRequest && len(out) > maxCouponCodesPerRequest {
		c.add(pair{"code", "custom"}, pair{"path", path}, pair{"message", "at most " + strconv.Itoa(maxCouponCodesPerRequest) + " coupon codes per request"})
	}
	return out
}

func (c *checker) items(v any, path []any, atLeast, minQuantity int64) []Item {
	list, ok := c.list(v, path, atLeast, MaxLines)
	if !ok {
		return nil
	}
	out := []Item{}
	for i, x := range list {
		here := at(path, i)
		if o, ok := c.object(x, here); ok {
			sku, _ := c.text(o.get("sku"), at(here, "sku"), -1, -1, nil)
			quantity, _ := c.integer(o.get("quantity"), at(here, "quantity"), minQuantity, MaxLineQuantity)
			out = append(out, Item{sku, quantity})
		}
	}
	return out
}

// quoteFields are the pricing inputs the cart routes share. CouponCode and CouponCodes nil mean "not sent".
type quoteFields struct {
	couponCode  *string
	couponCodes []string
	intent      Intent
	method      string
	points      int64
	country     string
}

func (c *checker) quote(o *object) (q quoteFields) {
	key := func(k string) []any { return []any{k} }
	word := func(k string) string {
		if s := c.optionalText(o.get(k), key(k), -1, -1, nil); s != nil {
			return *s
		}
		return ""
	}
	q.couponCode = c.singleCoupon(o.get("couponCode"))
	q.couponCodes = c.couponCodes(o.get("couponCodes"), key("couponCodes"), true)
	q.intent = Intent(c.choice(o.get("pricingIntent"), key("pricingIntent"), "preview", "checkout"))
	q.method = word("shippingMethodCode")
	if n := c.optionalInteger(o.get("redeemPoints"), key("redeemPoints"), 1, unbounded); n != nil {
		q.points = *n
	}
	q.country = word("shipCountry")
	return q
}

// stored is the codes a cart keeps: an empty single code means none.
func (q quoteFields) stored() []string {
	switch {
	case q.couponCodes != nil:
		return q.couponCodes
	case q.couponCode != nil && *q.couponCode != "":
		return []string{*q.couponCode}
	}
	return []string{}
}

// quoted is the codes a price is asked for: nil when the request named none, so that the cart's own apply.
func (q quoteFields) quoted() []string {
	if q.couponCodes == nil && q.couponCode == nil {
		return nil
	}
	return q.stored()
}

var jsonType = regexp.MustCompile(`(?i)^application/([a-z.-]+\+)?json(;[` + jsSpace + `]*[a-zA-Z0-9-]+=([^;]+))*$`)

const jsSpace = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// readBody decodes a JSON request body. A request with neither a content type nor a body reads as an empty object, so that
// the checks name what is missing.
func readBody(r *http.Request) (any, error) {
	contentType, _ := auth.Header(r, "Content-Type")
	unsupported := httpx.NewError(http.StatusUnsupportedMediaType, "BAD_REQUEST", "bad request")
	if contentType != "" && !jsonType.MatchString(contentType) {
		return nil, unsupported
	}
	raw := []byte{}
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	if contentType == "" {
		if len(raw) > 0 {
			return nil, unsupported
		}
		return &object{fields: map[string]any{}}, nil
	}
	v, err := decode(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")))
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON")
	}
	return v, nil
}

func decode(raw []byte) (any, error) {
	if !json.Valid(raw) {
		return nil, errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return decodeValue(d)
}

func decodeValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Number:
		f, _ := strconv.ParseFloat(string(t), 64) // out of range is ±Infinity, as in JavaScript
		return f, nil
	case json.Delim:
		if t == '[' {
			out := []any{}
			for d.More() {
				v, err := decodeValue(d)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			}
			_, err = d.Token()
			return out, err
		}
		o := &object{fields: map[string]any{}}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key := k.(string)
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			if _, seen := o.fields[key]; !seen {
				o.keys = append(o.keys, key)
			}
			o.fields[key] = v
		}
		_, err = d.Token()
		return o, err
	}
	return t, nil
}

// readQuery reads the query as the other engine does: a repeated name is a list, and a bad escape stays as it is.
func readQuery(r *http.Request) *object {
	o := &object{fields: map[string]any{}}
	unescape := func(s string) string {
		s = strings.ReplaceAll(s, "+", " ")
		if u, err := url.PathUnescape(s); err == nil {
			return u
		}
		return s
	}
	for _, part := range strings.Split(r.URL.RawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		key, value := unescape(k), unescape(v)
		switch old := o.fields[key].(type) {
		case nil:
			o.keys = append(o.keys, key)
			o.fields[key] = value
		case string:
			o.fields[key] = []any{old, value}
		case []any:
			o.fields[key] = append(old, value)
		}
	}
	return o
}

// coerced is Number(value) of a query value; a list is not a number.
func coerced(v any) any {
	switch x := v.(type) {
	case missing:
		return x
	case string:
		if n, ok := jsnum.Number(x); ok {
			return n
		}
	}
	return math.NaN()
}

func (c *checker) queryCouponCodes(v any) []string {
	path := []any{"couponCodes"}
	if v == (missing{}) {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		c.wrongType("string", v, path)
		return nil
	}
	inner := &checker{}
	var out []string
	parsed, err := decode([]byte(s))
	if err == nil {
		out = inner.couponCodes(parsed, nil, true)
	}
	if err != nil || len(inner.issues) > 0 {
		c.add(pair{"code", "custom"}, pair{"message", "couponCodes must be a JSON string array"}, pair{"path", path})
		return nil
	}
	return out
}

type legacyInput struct {
	claimID     string
	items       []legacyItem // nil: the browser had no saved cart
	couponCode  *string
	couponCodes []string
	countryCode *string
}

type legacyItem struct {
	variantID string
	quantity  int64
}

func (c *checker) legacy(v any) (in legacyInput) {
	o, ok := c.object(v, []any{})
	if !ok {
		return in
	}
	in.claimID, _ = c.text(o.get("claimId"), []any{"claimId"}, -1, -1, uuidFormat)
	if v := o.get("items"); v != nil {
		if list, ok := c.list(v, []any{"items"}, -1, 200); ok {
			in.items = []legacyItem{}
			for i, x := range list {
				here := []any{"items", i}
				if l, ok := c.object(x, here); ok {
					id, _ := c.text(l.get("variantId"), at(here, "variantId"), -1, -1, variantFormat)
					quantity, _ := c.integer(l.get("quantity"), at(here, "quantity"), 1, 9999)
					in.items = append(in.items, legacyItem{id, quantity})
				}
			}
		}
	}
	if v := o.get("couponCode"); v != nil {
		in.couponCode = c.optionalText(v, []any{"couponCode"}, -1, 200, nil)
	}
	in.couponCodes = c.couponCodes(o.get("couponCodes"), []any{"couponCodes"}, false)
	if v := o.get("countryCode"); v != nil {
		in.countryCode = c.optionalText(v, []any{"countryCode"}, -1, -1, upperCountry)
	}
	var extra []string
	for _, k := range jsKeyOrder(o.keys) {
		if !slices.Contains([]string{"claimId", "items", "couponCode", "couponCodes", "countryCode"}, k) {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		word, quoted := "Unrecognized key: ", make([]string, len(extra))
		if len(extra) > 1 {
			word = "Unrecognized keys: "
		}
		for i, k := range extra {
			quoted[i] = `"` + k + `"`
		}
		c.add(pair{"code", "unrecognized_keys"}, pair{"keys", extra}, pair{"path", []any{}}, pair{"message", word + strings.Join(quoted, ", ")})
	}
	return in
}

// jsKeyOrder puts array-index names first in ascending order, as JavaScript objects list them.
func jsKeyOrder(keys []string) []string {
	index := func(k string) (uint64, bool) {
		n, err := strconv.ParseUint(k, 10, 32)
		return n, err == nil && n < math.MaxUint32 && strconv.FormatUint(n, 10) == k
	}
	out := slices.Clone(keys)
	slices.SortStableFunc(out, func(a, b string) int {
		x, xi := index(a)
		y, yi := index(b)
		switch {
		case xi && yi:
			return int(int64(x) - int64(y))
		case xi:
			return -1
		case yi:
			return 1
		}
		return 0
	})
	return out
}
