package orderedit

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/shipping"
)

// Error is an edit the order cannot take. Message and Extra reach the admin.
type Error struct {
	Status        int
	Code, Message string
	Extra         jsval.Fields // facts beside the error, in the order TypeScript writes them
}

func (e *Error) Error() string { return e.Message }

func refuse(status int, code, message string, extra ...any) error {
	e := &Error{Status: status, Code: code, Message: message}
	for i := 0; i+1 < len(extra); i += 2 {
		e.Extra.Add(extra[i].(string), extra[i+1])
	}
	return e
}

func conflict(code, message string, extra ...any) error {
	return refuse(http.StatusConflict, code, message, extra...)
}

func unsupported(message string, extra ...any) error {
	return conflict("ORDER_PRICING_EDIT_UNSUPPORTED", message, extra...)
}

// Address is an address as an order stores it.
type Address struct {
	FullName   *string `json:"fullName"`
	Line1      *string `json:"line1"`
	Line2      *string `json:"line2"`
	City       *string `json:"city"`
	Province   *string `json:"province"`
	PostalCode *string `json:"postalCode"`
	Country    *string `json:"country"`
	Phone      *string `json:"phone"`
}

func filled(s string) *string {
	if s = jsnum.Trim(s); s == "" {
		return nil
	}
	return &s
}

func normalizeAddress(a AddressInput) *Address {
	return &Address{filled(value(a.FullName)), filled(a.Line1), filled(value(a.Line2)), filled(a.City), filled(value(a.Province)), filled(value(a.PostalCode)), filled(strings.ToUpper(a.Country)),
		filled(value(a.Phone))}
}

func scalar(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case map[string]any:
		return "[object Object]"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = scalar(e)
		}
		return strings.Join(parts, ",")
	}
	b, _ := jsonx.Marshal(v)
	return string(b)
}

// readAddress reads an order's stored address, under this engine's names or those of an import. nil is none.
func readAddress(raw json.RawMessage) *Address {
	var v any
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil
	}
	a, isObject := v.(map[string]any)
	if _, isList := v.([]any); !isObject && !isList {
		return nil
	}
	first := func(names ...string) *string {
		for _, n := range names {
			if s := filled(scalar(a[n])); s != nil {
				return s
			}
		}
		return nil
	}
	name := first("fullName")
	if name == nil {
		var parts []string
		for _, p := range []*string{first("firstName"), first("lastName")} {
			if p != nil {
				parts = append(parts, *p)
			}
		}
		if len(parts) > 0 {
			s := strings.Join(parts, " ")
			name = &s
		}
	}
	country := first("country", "countryCode")
	if country != nil {
		s := strings.ToUpper(*country)
		country = &s
	}
	return &Address{name, first("line1", "streetLine1"), first("line2", "streetLine2"), first("city"), first("province", "state"), first("postalCode", "postal_code", "zip"), country, first("phone", "phoneNumber")}
}

func sameText(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }

func sameAddress(a, b *Address) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameText(a.FullName, b.FullName) && sameText(a.Line1, b.Line1) && sameText(a.Line2, b.Line2) && sameText(a.City, b.City) && sameText(a.Province, b.Province) &&
		sameText(a.PostalCode, b.PostalCode) && sameText(a.Country, b.Country) && sameText(a.Phone, b.Phone)
}

func countryOf(a *Address) string {
	if a == nil {
		return ""
	}
	return value(a.Country)
}

// Variant is a product variant as stored.
type Variant struct {
	ID              string  `json:"id"`
	ProductID       string  `json:"productId"`
	SKU             string  `json:"sku"`
	Name            string  `json:"name"`
	Price           int64   `json:"price"`
	SalePrice       *int64  `json:"salePrice"`
	IsPreOrder      bool    `json:"isPreOrder"`
	PreOrderPrice   *int64  `json:"preOrderPrice"`
	BackorderLabel  *string `json:"backorderLabel"`
	FulfillmentType string  `json:"fulfillmentType"`
	AppKey          *string `json:"appKey"`
	StripePriceID   *string `json:"stripePriceId"`
	Enabled         bool    `json:"enabled"`
	DeletedAt       *string `json:"deletedAt"`
	row             json.RawMessage
}

func (v *Variant) MarshalJSON() ([]byte, error) { return v.row, nil }

func (v *Variant) UnmarshalJSON(b []byte) error {
	type plain Variant
	if err := json.Unmarshal(b, (*plain)(v)); err != nil {
		return err
	}
	v.row = slices.Clone(b)
	return nil
}

func (v *Variant) unitPrice(rule money.VariantPriceRule) int64 {
	return money.SelectUnitPrice(money.VariantPrices{Price: v.Price, SalePrice: v.SalePrice, IsPreOrder: v.IsPreOrder, PreOrderPrice: v.PreOrderPrice}, rule)
}

type originalLine struct {
	VariantID *string `json:"variantId"`
	SKU       string  `json:"sku"`
	Name      string  `json:"name"`
	UnitPrice int64   `json:"unitPrice"`
	Quantity  int64   `json:"quantity"`
}

// workingLine is a line as the edit leaves it. Quantity and CancelledQty are the billed view: units an earlier edit
// removed are out of both.
type workingLine struct {
	Key            string        `json:"key"`
	ID             *string       `json:"id"` // nil for a line this edit creates
	VariantID      *string       `json:"variantId"`
	SKU            string        `json:"sku"`
	Name           string        `json:"name"`
	UnitPrice      int64         `json:"unitPrice"`
	Quantity       int64         `json:"quantity"`
	FulfilledQty   int64         `json:"fulfilledQty"`
	RefundedQty    int64         `json:"refundedQty"`
	CancelledQty   int64         `json:"cancelledQty"`
	EditRemovedQty *int64        `json:"editRemovedQty,omitempty"`
	Original       *originalLine `json:"original"`
	CustomPrice    *bool         `json:"customPrice,omitempty"`
}

// locked units can never be removed: they shipped or were refunded.
func (l *workingLine) locked() int64 { return l.FulfilledQty + l.CancelledQty }

func open(quantity, fulfilled, cancelled int64) int64 { return max(0, quantity-fulfilled-cancelled) }

func (l *workingLine) repointed() bool {
	return l.Original != nil && !sameText(l.Original.VariantID, l.VariantID)
}

type workingAdjustment struct {
	ID     *string `json:"id"`
	Label  string  `json:"label"`
	Amount int64   `json:"amount"`
}

// chosenMethod is the method's whole row, as a prepared edit keeps it.
type chosenMethod struct {
	shipping.Method
	StoreID string `json:"storeId"`
	Enabled bool   `json:"enabled"`
}

type workingShipping struct {
	Kind   string        `json:"kind"` // keep | method | custom | none
	Method *chosenMethod `json:"method,omitempty"`
	Amount *int64        `json:"amount,omitempty"`
}

type keepPromotion struct {
	Kind string `json:"kind"`
}

type workingOrder struct {
	Lines             []*workingLine      `json:"lines"`
	Adjustments       []workingAdjustment `json:"adjustments"`
	CouponCodes       []string            `json:"couponCodes"`
	Promotion         keepPromotion       `json:"promotion"` // always keep: the coupons decide
	Shipping          workingShipping     `json:"shipping"`
	ShippingAddress   *Address            `json:"shippingAddress,omitempty"`
	BillingAddress    *Address            `json:"billingAddress,omitempty"`
	SaveToAddressBook bool                `json:"saveToAddressBook"`
}

type lookups struct {
	variants map[string]*Variant // by SKU
	coupons  []string            // codes that may be applied, as stored
	methods  map[string]*shipping.Method
	rule     money.VariantPriceRule
	storeID  string
}

func (l *lookups) variant(sku string) (*Variant, error) {
	v := l.variants[sku]
	if v == nil || !v.Enabled || v.DeletedAt != nil {
		return nil, conflict("VARIANT_UNAVAILABLE", "variant is not available: "+sku, "sku", sku)
	}
	return v, nil
}

func count(n int64) string { return strconv.FormatInt(n, 10) }

// apply makes the changes in order.
func (w *workingOrder) apply(ops []Op, look *lookups) error {
	var err error
	if w.CouponCodes, err = money.CanonicalCouponCodes(w.CouponCodes); err != nil {
		return err
	}
	line := func(id string) (*workingLine, error) {
		for _, l := range w.Lines {
			if l.ID != nil && *l.ID == id {
				return l, nil
			}
		}
		return nil, refuse(http.StatusBadRequest, "LINE_NOT_FOUND", "order line not found on this order", "lineId", id)
	}
	created := 0
	add := func(v *Variant, price, quantity int64, custom *bool) {
		created++
		w.Lines = append(w.Lines, &workingLine{Key: "new:" + strconv.Itoa(created), VariantID: &v.ID, SKU: v.SKU, Name: v.Name, UnitPrice: price, Quantity: quantity, CustomPrice: custom})
	}
	for _, op := range ops {
		switch op.Kind {
		case opQuantity, opRemoveLine:
			l, err := line(op.LineID)
			if err != nil {
				return err
			}
			if op.Kind == opRemoveLine {
				l.Quantity = l.locked()
				continue
			}
			if *op.Quantity < l.locked() {
				return conflict("LINE_LOCKED", l.SKU+": "+count(l.locked())+" unit(s) already shipped or refunded and cannot be removed", "lineId", *l.ID, "min", l.locked())
			}
			l.Quantity = *op.Quantity
		case opSwap:
			l, err := line(op.LineID)
			if err != nil {
				return err
			}
			v, err := look.variant(op.SKU)
			if err != nil {
				return err
			}
			movable := l.Quantity - l.locked()
			if movable <= 0 {
				return conflict("LINE_LOCKED", l.SKU+": every unit is already shipped or refunded", "lineId", *l.ID)
			}
			moved := movable
			if op.Quantity != nil {
				moved = *op.Quantity
			}
			if moved > movable {
				return conflict("LINE_LOCKED", l.SKU+": only "+count(movable)+" unit(s) can be swapped", "lineId", *l.ID, "movable", movable)
			}
			if sameText(&v.ID, l.VariantID) && moved == movable {
				continue
			}
			price := v.unitPrice(look.rule)
			if l.locked() == 0 && value(l.EditRemovedQty) == 0 && moved == l.Quantity {
				// No unit has a history, so the row takes the new variant and keeps its id.
				l.VariantID, l.SKU, l.Name, l.UnitPrice = &v.ID, v.SKU, v.Name, price
				continue
			}
			l.Quantity -= moved
			add(v, price, moved, nil)
		case opAdd:
			v, err := look.variant(op.SKU)
			if err != nil {
				return err
			}
			price, custom := v.unitPrice(look.rule), op.UnitPrice != nil
			if custom {
				price = *op.UnitPrice
			}
			add(v, price, *op.Quantity, &custom)
		case opApplyCoupon:
			found := 0
			for _, c := range look.coupons {
				if jsnum.Lower(c) == jsnum.Lower(*op.Code) {
					found++
				}
			}
			if found != 1 {
				return conflict("COUPON_NOT_FOUND", "coupon not found or not active: "+*op.Code, "code", *op.Code)
			}
			if w.CouponCodes, err = money.CanonicalCouponCodes(append(slices.Clone(w.CouponCodes), *op.Code)); err != nil {
				return err
			}
		case opRemoveCoupon:
			w.CouponCodes = slices.DeleteFunc(w.CouponCodes, func(c string) bool { return op.Code == nil || jsnum.Lower(c) == jsnum.Lower(*op.Code) })
		case opShippingMethod:
			m := look.methods[*op.Code]
			if m == nil {
				return conflict("SHIPPING_METHOD_NOT_FOUND", "shipping method not found: "+*op.Code, "code", *op.Code)
			}
			w.Shipping = workingShipping{Kind: "method", Method: &chosenMethod{*m, look.storeID, true}}
		case opShippingAmount:
			w.Shipping = workingShipping{Kind: "custom", Amount: &op.Amount}
		case opRemoveShipping:
			w.Shipping = workingShipping{Kind: "none"}
		case opAdjust:
			w.Adjustments = append(w.Adjustments, workingAdjustment{Label: op.Label, Amount: op.Amount})
		case opRemoveAdjustment:
			i := slices.IndexFunc(w.Adjustments, func(a workingAdjustment) bool { return a.ID != nil && *a.ID == op.AdjustmentID })
			if i < 0 {
				return refuse(http.StatusBadRequest, "ADJUSTMENT_NOT_FOUND", "adjustment not found on this order", "adjustmentId", op.AdjustmentID)
			}
			w.Adjustments = slices.Delete(w.Adjustments, i, i+1)
		case opAddress:
			a := normalizeAddress(op.Address)
			if op.AddressKind == "shipping" {
				w.ShippingAddress = a
			} else {
				w.BillingAddress = a
			}
			w.SaveToAddressBook = w.SaveToAddressBook || op.SaveAddress
		}
	}
	return nil
}

func addressOnly(ops []Op) bool {
	return len(ops) > 0 && !slices.ContainsFunc(ops, func(op Op) bool { return op.Kind != opAddress })
}

// changesEntitlements reports whether an edit adds, removes, swaps or resizes a line that carries a licence, a download
// or a subscription. Only a person may do that. A variant that cannot be found counts as one.
func changesEntitlements(lines []*workingLine, variants map[string]*Variant) bool {
	bearing := func(id *string) bool {
		v := variants[value(id)]
		return v == nil || effects.EntitlementBearing(v.FulfillmentType, v.AppKey) || value(v.StripePriceID) != ""
	}
	return slices.ContainsFunc(lines, func(l *workingLine) bool {
		o := l.Original
		if o == nil {
			return l.Quantity > 0 && bearing(l.VariantID)
		}
		return (l.repointed() || o.Quantity != l.Quantity) && (bearing(l.VariantID) || bearing(o.VariantID))
	})
}

type totalsView struct {
	Subtotal        int64 `json:"subtotal"`
	DiscountTotal   int64 `json:"discountTotal"`
	ShippingTotal   int64 `json:"shippingTotal"`
	TaxTotal        int64 `json:"taxTotal"`
	GrandTotal      int64 `json:"grandTotal"`
	AdjustmentTotal int64 `json:"adjustmentTotal"`
}

type lineView struct {
	ID           *string `json:"id"`
	SKU          string  `json:"sku"`
	Name         string  `json:"name"`
	UnitPrice    int64   `json:"unitPrice"`
	Quantity     int64   `json:"quantity"`
	LineTotal    int64   `json:"lineTotal"`
	FulfilledQty int64   `json:"fulfilledQty"`
	RefundedQty  int64   `json:"refundedQty"`
}

type adjustmentView struct {
	Label  string `json:"label"`
	Amount int64  `json:"amount"`
}

type shippingView struct {
	Amount     int64   `json:"amount"`
	Override   bool    `json:"override"`
	MethodCode *string `json:"methodCode"`
}

type promotionView struct {
	ID   string  `json:"id"`
	Code *string `json:"code"`
}

// orderView is one side of an edit as its row keeps it.
type orderView struct {
	Totals          totalsView       `json:"totals"`
	Lines           []lineView       `json:"lines"`
	Adjustments     []adjustmentView `json:"adjustments"`
	Shipping        shippingView     `json:"shipping"`
	Promotion       *promotionView   `json:"promotion"`
	ShippingAddress *Address         `json:"shippingAddress"`
	BillingAddress  *Address         `json:"billingAddress"`
	IsPreOrder      bool             `json:"isPreOrder"`
}

type lineDiff struct {
	LineID      *string `json:"lineId"`
	SKU         string  `json:"sku"`
	Name        string  `json:"name"`
	Change      string  `json:"change"` // unchanged | added | removed | quantity | swapped | repriced
	BeforeQty   int64   `json:"beforeQty"`
	AfterQty    int64   `json:"afterQty"`
	BeforeTotal int64   `json:"beforeTotal"`
	AfterTotal  int64   `json:"afterTotal"`
	FromSKU     *string `json:"fromSku,omitempty"`
}

// diffLines pairs the stored lines with the working ones; after holds the new line totals by key.
func diffLines(before []lineView, working []*workingLine, after map[string]money.ProjectedLine) []lineDiff {
	out := []lineDiff{}
	for _, l := range working {
		total := after[l.Key].LineTotal
		b := viewByID(before, l.ID)
		if b == nil {
			out = append(out, lineDiff{SKU: l.SKU, Name: l.Name, Change: "added", AfterQty: l.Quantity, AfterTotal: total})
			continue
		}
		d := lineDiff{LineID: l.ID, SKU: l.SKU, Name: l.Name, Change: "unchanged", BeforeQty: b.Quantity, AfterQty: l.Quantity, BeforeTotal: b.LineTotal, AfterTotal: total}
		switch {
		case l.Original != nil && l.SKU != l.Original.SKU:
			d.Change, d.FromSKU = "swapped", &b.SKU
		case l.Quantity == 0 && b.Quantity > 0:
			d.Change = "removed"
		case l.Quantity != b.Quantity:
			d.Change = "quantity"
		case total != b.LineTotal:
			d.Change = "repriced"
		}
		out = append(out, d)
	}
	return out
}

func viewByID(lines []lineView, id *string) *lineView {
	if id != nil {
		for i := range lines {
			if sameText(lines[i].ID, id) {
				return &lines[i]
			}
		}
	}
	return nil
}

// removedUnit is what one edit took off one line and the money it stood for there.
type removedUnit struct {
	OrderLineID string `json:"orderLineId"`
	SKU         string `json:"sku"`
	Quantity    int64  `json:"quantity"`
	Amount      int64  `json:"amount"`
}

func removedUnits(before []lineView, working []*workingLine, after map[string]money.ProjectedLine) []removedUnit {
	out := []removedUnit{}
	for _, l := range working {
		if b := viewByID(before, l.ID); b != nil && l.Quantity < b.Quantity {
			out = append(out, removedUnit{*b.ID, b.SKU, b.Quantity - l.Quantity, max(0, b.LineTotal-after[l.Key].LineTotal)})
		}
	}
	return out
}

func allowedSettlements(balance int64) []string {
	switch {
	case balance < 0:
		return []string{refundNow, leaveCredit}
	case balance > 0:
		return []string{sendPayLink, recordPayment, leaveDue}
	}
	return []string{}
}

// validateSettlement returns nil when nothing is owed either way, whatever the admin chose.
func validateSettlement(balance int64, s *Settlement) (*Settlement, error) {
	if balance == 0 {
		return nil, nil
	}
	allowed, owed, is := allowedSettlements(balance), "credit", "a credit"
	if balance > 0 {
		owed, is = "amount due", "due"
	}
	switch {
	case s == nil:
		return nil, refuse(http.StatusBadRequest, "SETTLEMENT_REQUIRED", "choose how to settle the "+owed, "allowed", allowed)
	case !slices.Contains(allowed, s.Type):
		return nil, refuse(http.StatusBadRequest, "SETTLEMENT_INVALID", s.Type+" is not valid when the balance is "+is, "allowed", allowed)
	case s.Type == recordPayment && s.Amount != nil && *s.Amount > balance:
		return nil, refuse(http.StatusBadRequest, "SETTLEMENT_INVALID", "recorded payment exceeds the amount due", "balance", balance)
	}
	return s, nil
}
