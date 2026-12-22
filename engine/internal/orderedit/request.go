package orderedit

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
)

// fields checks one JSON object of a body and collects its accepted form. The first failure is kept; the answer names it.
type fields struct {
	in     map[string]any
	at     string
	failed *string
	out    *bytes.Buffer // the accepted members, in the schema's order
}

func (f *fields) fail(name string) {
	if *f.failed == "" {
		*f.failed = strings.TrimSuffix(f.at+name, ".")
	}
}

func (f *fields) accept(name string, v any) {
	if f.out.Len() > 1 {
		f.out.WriteByte(',')
	}
	key, _ := jsonx.Marshal(name)
	value, ok := v.(json.RawMessage)
	if !ok {
		value, _ = jsonx.Marshal(v)
	}
	f.out.Write(key)
	f.out.WriteByte(':')
	f.out.Write(value)
}

func (f *fields) json() json.RawMessage { return json.RawMessage(f.out.String() + "}") }

func (f *fields) child(name string, v any) *fields {
	in, ok := v.(map[string]any)
	c := &fields{in: in, at: f.at + name + ".", failed: f.failed, out: bytes.NewBufferString("{")}
	if !ok {
		c.fail("")
	}
	return c
}

// bounds are lengths in characters; hi 0 is unbounded.
type bounds struct {
	lo, hi   int
	trim     bool
	optional bool
	nullable bool
	shape    *regexp.Regexp
}

func (f *fields) text(name string, b bounds) *string {
	v, ok := f.in[name]
	if !ok && b.optional {
		return nil
	}
	if ok && v == nil && b.nullable {
		f.accept(name, nil)
		return nil
	}
	s, isText := v.(string)
	if b.trim {
		s = jsnum.Trim(s)
	}
	if n := utf8.RuneCountInString(s); !isText || n < b.lo || b.hi > 0 && n > b.hi || b.shape != nil && !b.shape.MatchString(s) {
		f.fail(name)
		return nil
	}
	f.accept(name, s)
	return &s
}

func (f *fields) integer(name string, optional bool, lo, hi int64) *int64 {
	v, ok := f.in[name]
	if !ok && optional {
		return nil
	}
	x, isNumber := v.(float64)
	n, safe := jsnum.SafeInteger(x)
	if !isNumber || !safe || n < lo || n > hi {
		f.fail(name)
		return nil
	}
	f.accept(name, n)
	return &n
}

func (f *fields) flag(name string) *bool {
	v, ok := f.in[name]
	if !ok {
		return nil
	}
	b, isFlag := v.(bool)
	if !isFlag {
		f.fail(name)
		return nil
	}
	f.accept(name, b)
	return &b
}

func (f *fields) option(name string, options ...string) string {
	s, _ := f.in[name].(string)
	if !slices.Contains(options, s) {
		f.fail(name)
		return ""
	}
	f.accept(name, s)
	return s
}

func value[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// AddressInput is an address as an admin entered it.
type AddressInput struct {
	FullName, Line2, Province, PostalCode, Phone *string
	Line1, City, Country                         string
}

func readAddressInput(f *fields) AddressInput {
	line := func(name string, hi int) *string {
		return f.text(name, bounds{hi: hi, trim: true, optional: true, nullable: true})
	}
	var a AddressInput
	a.FullName = line("fullName", 200)
	a.Line1 = value(f.text("line1", bounds{lo: 1, hi: 200, trim: true}))
	a.Line2 = line("line2", 200)
	a.City = value(f.text("city", bounds{lo: 1, hi: 120, trim: true}))
	a.Province = line("province", 120)
	a.PostalCode = line("postalCode", 40)
	country, _ := f.in["country"].(string)
	if country = jsnum.Trim(country); utf8.RuneCountInString(country) == 2 {
		a.Country = strings.ToUpper(country)
		f.accept("country", a.Country)
	} else {
		f.fail("country")
	}
	a.Phone = line("phone", 60)
	return a
}

// Op is one staged change. Which fields are set depends on Kind.
type Op struct {
	Kind         string
	LineID       string
	SKU          string
	Code         *string // absent on a remove_coupon that removes every coupon
	Label        string
	AdjustmentID string
	Quantity     *int64
	UnitPrice    *int64
	Amount       int64
	AddressKind  string
	Address      AddressInput
	SaveAddress  bool
	JSON         json.RawMessage // as accepted: this, not what was sent, is hashed
}

const (
	opQuantity         = "set_quantity"
	opRemoveLine       = "remove_line"
	opSwap             = "swap_variant"
	opAdd              = "add_item"
	opApplyCoupon      = "apply_coupon"
	opRemoveCoupon     = "remove_coupon"
	opShippingMethod   = "set_shipping_method"
	opShippingAmount   = "set_shipping_amount"
	opRemoveShipping   = "remove_shipping"
	opAdjust           = "add_adjustment"
	opRemoveAdjustment = "remove_adjustment"
	opAddress          = "set_address"
)

func readOp(f *fields) (op Op) {
	id := bounds{shape: input.UUID}
	op.Kind = f.option("op", opQuantity, opRemoveLine, opSwap, opAdd, opApplyCoupon, opRemoveCoupon, opShippingMethod, opShippingAmount, opRemoveShipping, opAdjust, opRemoveAdjustment, opAddress)
	switch op.Kind {
	case opQuantity:
		op.LineID = value(f.text("lineId", id))
		op.Quantity = f.integer("quantity", false, 0, 100000)
	case opRemoveLine:
		op.LineID = value(f.text("lineId", id))
	case opSwap:
		op.LineID = value(f.text("lineId", id))
		op.SKU = value(f.text("sku", bounds{lo: 1}))
		op.Quantity = f.integer("quantity", true, 1, math.MaxInt64)
	case opAdd:
		op.SKU = value(f.text("sku", bounds{lo: 1}))
		op.Quantity = f.integer("quantity", false, 1, 100000)
		op.UnitPrice = f.integer("unitPrice", true, 0, math.MaxInt64)
	case opApplyCoupon, opRemoveCoupon:
		op.Code = f.text("code", bounds{lo: 1, hi: 255, optional: op.Kind == opRemoveCoupon})
	case opShippingMethod:
		op.Code = f.text("code", bounds{lo: 1})
	case opShippingAmount:
		op.Amount = value(f.integer("amount", false, 0, math.MaxInt64))
	case opAdjust:
		op.Label = value(f.text("label", bounds{lo: 1, hi: 120, trim: true}))
		if op.Amount = value(f.integer("amount", false, math.MinInt64, math.MaxInt64)); op.Amount == 0 {
			f.fail("amount")
		}
	case opRemoveAdjustment:
		op.AdjustmentID = value(f.text("adjustmentId", id))
	case opAddress:
		op.AddressKind = f.option("kind", "shipping", "billing")
		a := f.child("address", f.in["address"])
		op.Address = readAddressInput(a)
		f.accept("address", a.json())
		op.SaveAddress = value(f.flag("saveToAddressBook"))
	}
	op.JSON = f.json()
	return op
}

func opsJSON(ops []Op) json.RawMessage {
	out := []json.RawMessage{}
	for _, op := range ops {
		out = append(out, op.JSON)
	}
	b, _ := jsonx.Marshal(out)
	return b
}

// Settlement is how the admin chose to settle the balance.
type Settlement struct {
	Type      string
	PaymentID *string // refund_now
	Method    string  // record_payment, as are the next two
	Reference *string
	Amount    *int64
	JSON      json.RawMessage
}

const (
	refundNow     = "refund_now"
	leaveCredit   = "leave_credit"
	sendPayLink   = "send_pay_link"
	recordPayment = "record_payment"
	leaveDue      = "leave_due"
)

func readSettlement(f *fields) *Settlement {
	s := &Settlement{Type: f.option("type", refundNow, leaveCredit, sendPayLink, recordPayment, leaveDue)}
	switch s.Type {
	case refundNow:
		s.PaymentID = f.text("paymentId", bounds{optional: true, shape: input.UUID})
	case recordPayment:
		s.Method = f.option("method", "cash", "zelle", "check", "card_phone", "other")
		s.Reference = f.text("reference", bounds{hi: 200, trim: true, optional: true})
		s.Amount = f.integer("amount", true, 1, math.MaxInt64)
	}
	s.JSON = f.json()
	return s
}

func body(r *http.Request) (*fields, error) {
	raw, err := input.Raw(r)
	if err != nil {
		return nil, err
	}
	f := &fields{failed: new(string), out: bytes.NewBufferString("{")}
	if json.Unmarshal(raw, &f.in) != nil || f.in == nil {
		return nil, input.Invalid("")
	}
	return f, nil
}

func (f *fields) err() error {
	if *f.failed == "" {
		return nil
	}
	return input.Invalid(*f.failed)
}

func (f *fields) ops(atLeast int) []Op {
	rows, ok := f.in["ops"].([]any)
	if !ok {
		f.fail("ops")
		return nil
	}
	ops := make([]Op, len(rows))
	for i, row := range rows {
		if ops[i] = readOp(f.child("ops."+strconv.Itoa(i), row)); i > 200 && *f.failed != "" {
			break
		}
	}
	if len(rows) < atLeast || len(rows) > 100 {
		f.fail("ops")
	}
	return ops
}

// PricingOptions choose what an edit prices again. The zero request recalculates everything.
type PricingOptions struct {
	Shipping   bool `json:"recalculateShipping"`
	Promotions bool `json:"recalculateShippingPromotions"`
}

func (f *fields) pricing() PricingOptions {
	shipping, promotions := f.flag("recalculateShipping"), f.flag("recalculateShippingPromotions")
	o := PricingOptions{Shipping: shipping == nil || *shipping}
	o.Promotions = o.Shipping
	if promotions != nil {
		o.Promotions = *promotions
	}
	return o
}
