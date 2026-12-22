package checkout

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout/jsvalue"
	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// request is a checkout body that passed its schema. A pointer or a nil slice means "not sent", which often differs from
// an empty value.
type request struct {
	items             []cart.Item
	method            string // an empty method code means none
	couponCode        *string
	couponCodes       []string
	acceptedQuoteHash *string
	giftCardCode      *string
	redeemPoints      int64 // 0: not sent
	cartToken         *string
	expectedRevision  *int64
	email             *string
	shipTo, billTo    *address
	legalAcceptance   any
	extensions        json.RawMessage // nil: not sent
	attribution       any
	tracking          any
	backorderSKUs     []string // nil: an older storefront, nothing to acknowledge

	// methodSent keeps "" apart from absent for the fingerprint.
	methodSent *string
}

// cartRef is the token of the server cart; an empty token means the legacy path with client items.
func (q *request) cartRef() string {
	if q.cartToken == nil {
		return ""
	}
	return *q.cartToken
}

func (q *request) country() string {
	if q.shipTo == nil || q.shipTo.Country == nil {
		return ""
	}
	return *q.shipTo.Country
}

// coupons is the codes the order is priced with: a list, else the single code ("" removes them all), else the cart's.
func (q *request) coupons(row *cart.Row) []string {
	switch {
	case q.couponCodes != nil:
		return q.couponCodes
	case q.couponCode != nil && *q.couponCode != "":
		return []string{*q.couponCode}
	case q.couponCode == nil && row != nil:
		return row.CouponCodes
	}
	return []string{}
}

// quotedCoupons is the codes a conflict's cart is priced with, nil for the cart's own.
func (q *request) quotedCoupons() []string {
	if q.couponCodes == nil && q.couponCode == nil {
		return nil
	}
	return q.coupons(nil)
}

func (q *request) contact() string {
	if q.email == nil {
		return ""
	}
	return auth.NormalizeEmail(*q.email)
}

// address is the shape an order stores: the address book's names, whichever names the client used. An unknown field is
// dropped, a value is trimmed, and a blank one is absent.
type address struct {
	FullName   *string `json:"fullName"`
	Line1      *string `json:"line1"`
	Line2      *string `json:"line2"`
	City       *string `json:"city"`
	Province   *string `json:"province"`
	PostalCode *string `json:"postalCode"`
	Country    *string `json:"country"`
	Phone      *string `json:"phone"`
}

func normalizeAddress(o *jsvalue.Object) *address {
	if o == nil {
		return nil
	}
	first := func(names ...string) *string {
		for _, n := range names {
			if v, _ := o.Get(n); v != nil {
				if s := jsnum.Trim(jsvalue.Text(v)); s != "" {
					return &s
				}
			}
		}
		return nil
	}
	a := &address{first("fullName"), first("line1", "streetLine1"), first("line2", "streetLine2"), first("city"), first("province", "state"),
		first("postalCode", "postal_code", "zip"), first("country", "countryCode"), first("phone", "phoneNumber")}
	if a.FullName == nil {
		given, family := first("firstName"), first("lastName")
		switch {
		case given != nil && family != nil:
			both := *given + " " + *family
			a.FullName = &both
		case given != nil:
			a.FullName = given
		default:
			a.FullName = family
		}
	}
	return a
}

func (a *address) rules() checkoutrules.Address {
	if a == nil {
		return nil
	}
	out := checkoutrules.Address{}
	for k, v := range map[string]*string{"fullName": a.FullName, "line1": a.Line1, "line2": a.Line2, "city": a.City, "province": a.Province,
		"postalCode": a.PostalCode, "country": a.Country, "phone": a.Phone} {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

var (
	errRequest = httpx.NewError(http.StatusBadRequest, "INVALID_CHECKOUT_REQUEST", "Invalid checkout request")
	hashShape  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	emailShape = regexp.MustCompile(`^(?:[A-Za-z0-9_'+\-]+\.)*[A-Za-z0-9_'+\-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)
	jsonType   = regexp.MustCompile(`(?i)^application/([a-z.-]+\+)?json(;[\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]*[a-zA-Z0-9-]+=([^;]+))*$`)
)

// readKey checks the Idempotency-Key header. "" means none was sent: an empty header is refused.
func readKey(r *http.Request) (string, error) {
	key, sent := auth.Header(r, "Idempotency-Key")
	if sent && (key == "" || jsnum.Len(key) > 200) {
		e := httpx.NewError(http.StatusBadRequest, "INVALID_CHECKOUT_REQUEST", "Invalid Idempotency-Key header")
		e.Param = "idempotency-key"
		return "", e
	}
	return key, nil
}

// readRequest reads and checks the body. A request with neither a body nor a content type passes the other engine's
// checks and fails later, on the missing items; it is returned as nil.
func readRequest(r *http.Request) (*request, error) {
	contentType, _ := auth.Header(r, "Content-Type")
	unsupported := httpx.NewError(http.StatusUnsupportedMediaType, "BAD_REQUEST", "bad request")
	if contentType != "" && !jsonType.MatchString(contentType) {
		return nil, unsupported
	}
	var raw []byte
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
		return nil, nil
	}
	v, err := jsvalue.Parse(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")))
	if err != nil {
		return nil, httpx.NewError(http.StatusBadRequest, "INVALID_JSON", "request body is not valid JSON")
	}
	o, ok := v.(*jsvalue.Object)
	if !ok {
		return nil, errRequest
	}
	f := fields{o: o, ok: true}
	q := &request{items: f.items(), couponCode: f.text("couponCode"), giftCardCode: f.text("giftCardCode"), cartToken: f.text("cartToken"), methodSent: f.text("shippingMethodCode"),
		email: f.text("email"), acceptedQuoteHash: f.text("acceptedQuoteHash"), expectedRevision: f.integer("expectedRevision", -jsnum.MaxSafeInteger, jsnum.MaxSafeInteger),
		shipTo: normalizeAddress(f.record("shippingAddress")), billTo: normalizeAddress(f.record("billingAddress"))}
	f.integer("shipping", 0, jsnum.MaxSafeInteger) // accepted from older clients and ignored: the server sets the price
	if q.methodSent != nil {
		q.method = *q.methodSent
	}
	if n := f.integer("redeemPoints", 1, 1_000_000_000); n != nil {
		q.redeemPoints = *n
	}
	f.require(q.email == nil || emailShape.MatchString(*q.email))
	f.require(q.acceptedQuoteHash == nil || hashShape.MatchString(*q.acceptedQuoteHash))
	f.require(q.couponCode == nil || fitsCode(*q.couponCode))
	q.couponCodes = f.texts("couponCodes", 20, func(s string) bool { return s != "" && fitsCode(s) })
	q.backorderSKUs = f.texts("backorderSkus", 200, func(string) bool { return true })
	if claim := f.record("legalAcceptance"); claim != nil {
		q.legalAcceptance = claim
	}
	if ext := f.record("extensions"); ext != nil {
		if q.extensions, err = jsvalue.Stringify(ext); err != nil {
			return nil, err
		}
	}
	if v, sent := o.Get("attribution"); sent {
		q.attribution = jsvalue.Plain(v)
		f.require(len(checkoutrules.ValidateAttribution(q.attribution, keysOf(v))) == 0)
	}
	if v, sent := o.Get("tracking"); sent {
		q.tracking = jsvalue.Plain(v)
		f.require(len(checkoutrules.ValidateTracking(q.tracking, keysOf(v))) == 0)
	}
	if !f.ok {
		return nil, errRequest
	}
	return q, nil
}

func keysOf(v any) []string {
	if o, ok := v.(*jsvalue.Object); ok {
		return o.Keys
	}
	return nil
}

// fields reads an object against its schema. Which field was wrong does not matter: every failure gives one answer.
type fields struct {
	o  *jsvalue.Object
	ok bool
}

func (f *fields) require(ok bool) { f.ok = f.ok && ok }

func (f *fields) text(name string) *string {
	v, sent := f.o.Get(name)
	if !sent {
		return nil
	}
	s, ok := v.(string)
	f.require(ok)
	return &s
}

func (f *fields) integer(name string, lo, hi float64) *int64 {
	v, sent := f.o.Get(name)
	if !sent {
		return nil
	}
	x, ok := v.(float64)
	n, whole := jsnum.SafeInteger(x)
	f.require(ok && whole && x >= lo && x <= hi)
	return &n
}

// record is an object with any fields, nil when it was not sent.
func (f *fields) record(name string) *jsvalue.Object {
	v, sent := f.o.Get(name)
	if !sent {
		return nil
	}
	o, ok := v.(*jsvalue.Object)
	f.require(ok)
	if !ok {
		return nil
	}
	out := jsvalue.NewObject()
	for _, k := range o.Keys {
		if k != "__proto__" { // the schema library drops it
			v, _ := o.Get(k)
			out.Set(k, v)
		}
	}
	return out
}

// fitsCode is the pricing stack's bound on a coupon code, in UTF-16 units.
func fitsCode(code string) bool { return jsnum.Len(code) <= 255 }

func (f *fields) texts(name string, most int, valid func(string) bool) []string {
	v, sent := f.o.Get(name)
	if !sent {
		return nil
	}
	list, ok := v.([]any)
	f.require(ok && len(list) <= most)
	out := []string{}
	for _, x := range list {
		s, ok := x.(string)
		f.require(ok && valid(s))
		out = append(out, s)
	}
	return out
}

func (f *fields) items() []cart.Item {
	v, _ := f.o.Get("items")
	list, ok := v.([]any)
	f.require(ok && len(list) >= 1 && len(list) <= cart.MaxLines)
	out := []cart.Item{}
	for _, x := range list {
		o, ok := x.(*jsvalue.Object)
		f.require(ok)
		if !ok {
			continue
		}
		line := fields{o: o, ok: true}
		sku, quantity := line.text("sku"), line.integer("quantity", 1, jsnum.MaxSafeInteger)
		if f.require(line.ok && sku != nil && quantity != nil); !f.ok {
			return nil
		}
		out = append(out, cart.Item{SKU: *sku, Quantity: *quantity})
	}
	return out
}

func pathToken(r *http.Request) string {
	v := r.PathValue("token")
	if r.URL.RawPath != "" { // the router matched the escaped path
		if u, err := url.PathUnescape(v); err == nil {
			return u
		}
	}
	return v
}

// extra is one field an error carries beside its "error" object.
type extra struct {
	key   string
	value any
}

// refuse writes a refusal with its extra fields first, in the order given.
func refuse(w http.ResponseWriter, r *http.Request, no *refusal) error {
	b, e := []byte{'{'}, no.answer
	for _, x := range append(slices.Clone(no.extras), extra{"error", struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Param     string `json:"param,omitempty"`
		RequestID string `json:"requestId,omitempty"`
	}{e.Code, e.Message, e.Param, httpx.RequestID(r.Context())}}) {
		k, err := jsonx.Marshal(x.key)
		if err != nil {
			return err
		}
		v, err := jsonx.Marshal(x.value)
		if err != nil {
			return err
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_, err := w.Write(append(b, '}'))
	return err
}
