package money

import (
	"cmp"
	"math"
	"regexp"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// CreditHasNoBasis is the coupon status of a usable credit on an order with nothing left to pay for (#494).
const CreditHasNoBasis = "Nothing to apply this credit to"

var (
	currencyShape = regexp.MustCompile(`^[A-Z]{3}$`)
	digestShape   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func sameCode(a, b string) bool { return jsnum.Lower(a) == jsnum.Lower(b) }

func canonicalCodes(codes []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range codes {
		if c == "" || jsnum.Len(c) > 255 {
			throw("Invalid coupon code")
		}
		if k := jsnum.Lower(c); !seen[k] {
			seen[k] = true
			out = append(out, c)
		}
	}
	return out
}

// CanonicalCouponCodes drops repeats without regard to case, keeping the first spelling.
func CanonicalCouponCodes(codes []string) (out []string, err error) {
	defer catch(&err)
	return canonicalCodes(codes), nil
}

// ProrateSigned floors signed shares, then gives the missing cents to the largest fractional errors, earlier unit first.
// The sign is never removed first: -1 across two equal weights is [0, -1].
func ProrateSigned(weights []int64, amount int64) (out []int64, err error) {
	defer catch(&err)
	return prorate(weights, amount), nil
}

func prorate(weights []int64, amount int64) []int64 {
	signed(amount, "Proration amount")
	if len(weights) == 0 {
		if amount != 0 {
			throw("Cannot distribute money without units")
		}
		return []int64{}
	}
	for _, w := range weights {
		unsigned(w, "Proration weight")
	}
	total := sum(weights...)
	type part struct {
		i   int
		err float64
	}
	shares, parts := make([]int64, len(weights)), make([]part, len(weights))
	for i, w := range weights {
		v := float64(amount) / float64(len(weights))
		if total != 0 {
			v = float64(float64(amount) * float64(float64(w)/float64(total)))
		}
		f := math.Floor(v)
		shares[i], parts[i] = int64(f), part{i, v - f}
	}
	missing := amount - sum(shares...)
	slices.SortStableFunc(parts, func(a, b part) int { return cmp.Compare(b.err, a.err) })
	for _, p := range parts {
		if missing <= 0 {
			break
		}
		shares[p.i]++
		missing--
	}
	if missing != 0 || sum(shares...) != amount {
		throw("Signed proration did not conserve money")
	}
	return shares
}

func ones(n int64) []int64 {
	out := make([]int64, n)
	for i := range out {
		out[i] = 1
	}
	return out
}

type workingLine struct {
	in          StackLine
	adjustments []int64
}

type lineFacts struct{ net, gross, unitNet, unitGross int64 }

func taxFactor(bps int64) float64 { return 1 + float64(bps)/10000 }

func (l *workingLine) facts() lineFacts {
	adjustment := 0.0
	if l.in.Quantity != 0 {
		adjustment = float64(sum(l.adjustments...)) / float64(max(l.in.PlacedQuantity, l.in.Quantity))
	}
	list := float64(l.in.UnitListPrice) + adjustment
	if list < 0 {
		throw("Discount distribution exceeds line basis")
	}
	net, gross := list, list
	if l.in.PriceIncludesTax {
		net = list / taxFactor(l.in.TaxRateBps)
	} else {
		gross = float64(list * taxFactor(l.in.TaxRateBps))
	}
	q := float64(l.in.Quantity)
	return lineFacts{rounded(float64(net * q)), rounded(float64(gross * q)), rounded(net), rounded(gross)}
}

func stackTotals(lines []*workingLine) NetGross {
	return NetGross{sumOf(lines, func(l *workingLine) int64 { return l.facts().net }), sumOf(lines, func(l *workingLine) int64 { return l.facts().gross })}
}

func pick(gross bool, v NetGross) int64 {
	if gross {
		return v.Gross
	}
	return v.Net
}

func validateRetained(in *StackInput) {
	s := in.RetainedShipping
	ids := map[string]bool{}
	for _, l := range s.Lines {
		ids[l.SourceID] = true
	}
	if !digestShape.MatchString(s.SourceDigest) || !slices.Contains([]string{"keep", "revalidate-promotions", "recalculate-keep-promotions"}, s.Mode) || len(ids) != len(s.Lines) {
		throw("Invalid retained shipping")
	}
	for _, l := range s.Lines {
		if l.SourceID == "" {
			throw("Invalid source shipping identity")
		}
		signed(l.Net, "Source shipping net")
		signed(l.Gross, "Source shipping gross")
	}
	if sumOf(s.Lines, func(l ShippingLine) int64 { return l.Net }) != in.Shipping {
		throw("Source shipping total differs")
	}
	if s.RepricedBasis != nil || s.Mode == "recalculate-keep-promotions" {
		if s.Mode == "keep" {
			throw("Unexpected source shipping repricing basis")
		}
		if s.RepricedBasis == nil || len(*s.RepricedBasis) != len(s.Lines) {
			throw("Source shipping repricing basis absent")
		}
		for i, b := range *s.RepricedBasis {
			if b.SourceID != s.Lines[i].SourceID {
				throw("Source shipping repricing identity")
			}
			signed(b.Amount, "Repriced shipping")
			unsigned(b.TaxRateBps, "Repriced shipping tax")
		}
	}
	if s.Carriers == nil {
		return
	}
	if len(*s.Carriers) != len(s.Lines) {
		throw("Source shipping carrier closure")
	}
	keys, members := map[string]bool{}, map[string]bool{}
	for _, l := range in.Lines {
		keys[l.Key] = true
	}
	for i, c := range *s.Carriers {
		if c.SourceID != s.Lines[i].SourceID || (c.MethodCode != nil && *c.MethodCode == "") {
			throw("Source shipping carrier identity")
		}
		for _, k := range c.LineKeys {
			if !keys[k] || members[k] {
				throw("Source shipping carrier membership")
			}
			members[k] = true
		}
	}
}

// CalculatePromotionStack prices a cart with any number of promotions. Item promotions run first, line by line; order
// promotions follow, each seeing what earlier ones left; then points; then free shipping.
func CalculatePromotionStack(in StackInput) (out *StackTotals, err error) {
	defer catch(&err)
	if !slices.Contains([]string{"AddingItems", "ArrangingPayment", "PaymentSettled"}, in.Phase) || !currencyShape.MatchString(in.Currency) {
		throw("Invalid pricing context")
	}
	lowest := int64(0)
	if in.RetainedShipping != nil {
		lowest = -MaxCents
	}
	between(in.Shipping, "Shipping", lowest, MaxCents)
	unsigned(in.ShippingTaxRateBps, "Shipping tax rate")
	if in.RetainedShipping != nil {
		validateRetained(&in)
	}
	codes := canonicalCodes(in.CouponCodes)
	keys := map[string]bool{}
	lines := make([]*workingLine, len(in.Lines))
	for i, l := range in.Lines {
		if l.Key == "" || keys[l.Key] {
			throw("Line keys must be unique")
		}
		keys[l.Key] = true
		unsigned(l.Quantity, "Quantity")
		unsigned(l.PlacedQuantity, "Placed quantity")
		unsigned(l.UnitListPrice, "Unit price")
		unsigned(l.TaxRateBps, "Tax rate")
		unsigned(l.UnitListPrice*l.Quantity, "Line price")
		w := &workingLine{in: l}
		for _, a := range l.prior() {
			w.adjustments = append(w.adjustments, between(a.Amount, "Prior adjustment", -MaxCents, 0))
		}
		lines[i] = w
	}
	bare := make([]*workingLine, len(lines))
	for i, l := range lines {
		bare[i] = &workingLine{in: l.in}
	}
	before := stackTotals(bare)
	promotions := slices.Clone(in.Promotions)
	slices.SortStableFunc(promotions, func(a, b ResolvedPromotion) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Sequence, b.Sequence))
	})
	ids := map[string]bool{}
	for _, p := range promotions {
		if p.ID == "" || ids[p.ID] {
			throw("Promotion identities must be unique")
		}
		ids[p.ID] = true
		signed(p.Priority, "Promotion priority")
		unsigned(p.Sequence, "Promotion sequence")
		if !slices.Contains([]string{"percentage", "fixed", "free_shipping", "account_credit"}, p.Kind) || (p.Scope != "order" && p.Scope != "line") {
			throw("Unsupported promotion")
		}
		if p.Kind == "percentage" {
			if !(p.Value >= 0 && p.Value <= 100) {
				throw("Invalid percentage")
			}
		} else if v, ok := jsnum.SafeInteger(p.Value); !ok || v < 0 || v > MaxCents {
			throw("Promotion value must fit integer cents")
		}
		if p.Kind == "account_credit" {
			if p.Credit == nil || p.Scope != "order" {
				throw("Credit must be an order action")
			}
			unsigned(p.Credit.AvailableCents, "Credit budget")
		}
	}
	for _, l := range in.Lines {
		for _, a := range l.prior() {
			if a.Kind != "item" && a.Kind != "order" {
				throw("Invalid prior adjustment kind")
			}
			if a.Kind == "order" && a.PromotionID != "" && ids[a.PromotionID] {
				throw("Current order promotion already present in prior adjustments")
			}
		}
	}
	s := &stack{in: &in, lines: lines, promotions: promotions, codes: codes, accepted: map[string]bool{}, reasons: map[string]string{}, applied: []*AppliedPromotion{}}
	s.itemStage()
	s.orderStage()
	points := s.points()
	final := stackTotals(lines)
	return s.finish(before, final, points), nil
}

type stack struct {
	in         *StackInput
	lines      []*workingLine
	promotions []ResolvedPromotion
	codes      []string
	applied    []*AppliedPromotion
	accepted   map[string]bool
	reasons    map[string]string
}

func (s *stack) withCode(code string) (found []*ResolvedPromotion) {
	for i := range s.promotions {
		if p := &s.promotions[i]; p.Code != nil && sameCode(*p.Code, code) {
			found = append(found, p)
		}
	}
	return
}

func (s *stack) eligible(p *ResolvedPromotion) bool {
	if p.Code != nil {
		if !slices.ContainsFunc(s.codes, func(c string) bool { return sameCode(c, *p.Code) }) {
			return false
		}
		if len(s.withCode(*p.Code)) != 1 {
			s.reasons[p.ID] = "Ambiguous coupon code"
			return false
		}
	}
	if p.Kind == "account_credit" && p.Credit.AvailableCents <= 0 {
		s.reasons[p.ID] = "Credit unavailable"
		return false
	}
	now := stackTotals(s.lines)
	if p.Kind == "account_credit" && pick(s.in.PricesIncludeTax, now) <= 0 { // #494: a credit with nothing to pay for does not apply
		s.reasons[p.ID] = CreditHasNoBasis
		return false
	}
	reason := EvaluateConditions(p.Conditions, CouponContext{Subtotal: pick(s.in.PricesIncludeTax, now), NetSubtotal: &now.Net, GrossSubtotal: &now.Gross,
		ActiveVerifications: s.in.CouponContext.ActiveVerifications, Items: s.in.CouponContext.Items})
	if reason != "" {
		s.reasons[p.ID] = reason
	}
	return reason == ""
}

func (s *stack) entry(id string) *AppliedPromotion {
	for _, e := range s.applied {
		if e.PromotionID == id {
			return e
		}
	}
	return nil
}

func addUnits(a, b []int64) []int64 {
	out := make([]int64, len(a))
	for i := range a {
		out[i] = a[i]
		if i < len(b) {
			out[i] = sum(a[i], b[i])
		}
	}
	return out
}

func (s *stack) record(p *ResolvedPromotion, amount, grossBefore int64, allocations []LineAllocation, requested int64) *AppliedPromotion {
	e := s.entry(p.ID)
	if e == nil {
		basis := "net"
		if s.in.PricesIncludeTax {
			basis = "gross"
		}
		e = &AppliedPromotion{PromotionID: p.ID, Kind: p.Kind, Basis: basis, LineAllocations: []LineAllocation{}}
		s.applied = append(s.applied, e)
	}
	e.Amount = sum(e.Amount, amount)
	e.RequestedAmount = sum(e.RequestedAmount, requested)
	e.AmountWithTax = sum(e.AmountWithTax, stackTotals(s.lines).Gross-grossBefore)
	for _, a := range allocations {
		i := slices.IndexFunc(e.LineAllocations, func(x LineAllocation) bool { return x.LineKey == a.LineKey })
		if i < 0 {
			e.LineAllocations = append(e.LineAllocations, a)
			continue
		}
		x := &e.LineAllocations[i]
		x.Amount = sum(x.Amount, a.Amount)
		x.Units = addUnits(x.Units, a.Units)
		x.SourceAdjustmentAmount = sum(x.SourceAdjustmentAmount, a.SourceAdjustmentAmount)
		x.SourceUnits = addUnits(x.SourceUnits, a.SourceUnits)
		x.SourceDiscountAmount = sum(x.SourceDiscountAmount, a.SourceDiscountAmount)
		x.SourceDiscountAmountWithTax = sum(x.SourceDiscountAmountWithTax, a.SourceDiscountAmountWithTax)
	}
	s.accepted[p.ID] = true
	return e
}

// adjust applies a requested (negative) amount to one line, capped at what the line is worth.
func (s *stack) adjust(l *workingLine, requested int64) LineAllocation {
	before := l.facts()
	worth := before.net
	if l.in.PriceIncludesTax {
		worth = before.gross
	}
	amount := max(-worth, requested)
	sourceUnits := prorate(ones(l.in.Quantity), requested)
	if amount != 0 {
		l.adjustments = append(l.adjustments, amount)
	}
	after := l.facts()
	delta := after.net - before.net
	if s.in.PricesIncludeTax {
		delta = after.gross - before.gross
	}
	exposed := float64(amount*l.in.Quantity) / float64(max(l.in.PlacedQuantity, l.in.Quantity))
	net, gross := exposed, exposed
	if l.in.PriceIncludesTax {
		net = exposed / taxFactor(l.in.TaxRateBps)
	} else {
		gross = float64(exposed * taxFactor(l.in.TaxRateBps))
	}
	return LineAllocation{l.in.Key, delta, prorate(ones(l.in.Quantity), delta), amount, sourceUnits, rounded(net), rounded(gross)}
}

func (s *stack) itemStage() {
	for _, l := range s.lines {
		for i := range s.promotions {
			p := &s.promotions[i]
			if p.Scope != "line" || p.Kind == "free_shipping" || l.in.Quantity == 0 || !s.eligible(p) {
				continue
			}
			now := l.facts()
			gross := stackTotals(s.lines).Gross
			basis := now.net
			if l.in.PriceIncludesTax {
				basis = now.gross
			}
			requested := -min(int64(p.Value), basis)
			if p.Kind == "percentage" {
				requested = rounded(float64(float64(-basis)*p.Value) / 100)
			}
			a := s.adjust(l, requested)
			s.record(p, a.Amount, gross, []LineAllocation{a}, requested)
		}
	}
}

func (s *stack) active() (out []*workingLine) {
	for _, l := range s.lines {
		if l.in.Quantity > 0 {
			out = append(out, l)
		}
	}
	return
}

func (s *stack) spread(amount int64) []LineAllocation {
	active := s.active()
	weights := make([]int64, len(active))
	for i, l := range active {
		weights[i] = l.facts().gross
	}
	out := make([]LineAllocation, len(active))
	if len(active) == 0 {
		return out
	}
	for i, share := range prorate(weights, amount) {
		out[i] = s.adjust(active[i], share)
	}
	return out
}

func allocated(as []LineAllocation) int64 {
	return sumOf(as, func(a LineAllocation) int64 { return a.Amount })
}

func (s *stack) orderStage() {
	for i := range s.promotions {
		p := &s.promotions[i]
		if p.Scope != "order" || p.Kind == "free_shipping" || !s.eligible(p) {
			continue
		}
		now := stackTotals(s.lines)
		basis := pick(s.in.PricesIncludeTax, now)
		var amount int64
		switch p.Kind {
		case "percentage":
			amount = rounded(float64(float64(-basis)*p.Value) / 100)
		case "account_credit":
			amount = -min(p.Credit.AvailableCents, max(0, basis))
		default:
			amount = -min(int64(p.Value), max(0, basis))
		}
		as := s.spread(amount)
		s.record(p, allocated(as), now.Gross, as, amount)
	}
}

func (s *stack) points() int64 {
	points := min(unsigned(s.in.PointsDiscount, "Points discount"), pick(s.in.PricesIncludeTax, stackTotals(s.lines)))
	if points == 0 {
		return 0
	}
	if len(s.active()) == 0 {
		prorate(nil, -points)
	}
	return -allocated(s.spread(-points))
}

func (s *stack) finish(before, final NetGross, points int64) *StackTotals {
	in := s.in
	shipping := in.Shipping
	var retained *[]ShippingLine
	if in.RetainedShipping != nil {
		c := append([]ShippingLine{}, in.RetainedShipping.Lines...)
		retained = &c
	}
	netOf := func(l ShippingLine) int64 { return l.Net }
	grossOf := func(l ShippingLine) int64 { return l.Gross }
	shippingGross := func(v int64) int64 {
		switch {
		case retained != nil:
			return sumOf(*retained, grossOf)
		case in.ShippingIncludesTax:
			return v
		default:
			return rounded(float64(float64(v) * taxFactor(in.ShippingTaxRateBps)))
		}
	}
	for i := range s.promotions {
		p := &s.promotions[i]
		if (in.RetainedShipping != nil && in.RetainedShipping.Mode != "revalidate-promotions") || (p.Kind != "free_shipping" && !p.FreeShipping) || !(s.accepted[p.ID] || s.eligible(p)) {
			continue
		}
		old, oldGross := shipping, shippingGross(shipping)
		shipping = 0
		if retained != nil {
			for j := range *retained {
				(*retained)[j].Net, (*retained)[j].Gross = 0, 0
			}
		}
		e := s.record(p, -old, final.Gross, nil, -old)
		e.AmountWithTax = sum(e.AmountWithTax, -oldGross)
		if retained != nil {
			if e.ShippingAdjustment == nil {
				e.ShippingAdjustment = &NetGross{}
			}
			e.ShippingAdjustment.Net = sum(e.ShippingAdjustment.Net, -old)
			e.ShippingAdjustment.Gross = sum(e.ShippingAdjustment.Gross, -oldGross)
		}
	}
	shipGross := shippingGross(shipping)
	shipNet := shipping
	switch {
	case retained != nil:
		shipNet = sumOf(*retained, netOf)
	case in.ShippingIncludesTax:
		shipNet = rounded(float64(shipping) / taxFactor(in.ShippingTaxRateBps))
	}

	var adjustments []Adjustment
	if in.Adjustments != nil {
		adjustments = *in.Adjustments
	}
	for _, a := range adjustments {
		signed(a.Amount, "Order adjustment")
	}
	adjustmentTotal := sumOf(adjustments, func(a Adjustment) int64 { return a.Amount })
	taxable := sumOf(adjustments, func(a Adjustment) int64 {
		if a.taxable() && a.SourceSurcharge == nil {
			return a.Amount
		}
		return 0
	})
	var rate int64
	if len(s.lines) > 0 {
		rate = s.lines[0].in.TaxRateBps
	}
	scalarTax := rounded(float64(taxable*rate) / 10000)
	if in.PricesIncludeTax {
		scalarTax = taxable - rounded(float64(taxable)/taxFactor(rate))
	}
	var charges []*SourceCharge
	seen := map[string]bool{}
	for _, a := range adjustments {
		c := a.SourceSurcharge
		if c == nil {
			continue
		}
		if c.SourceID == "" || !digestShape.MatchString(c.SourceDigest) || signed(c.Net, "Source surcharge net") != a.Amount {
			throw("Invalid source surcharge")
		}
		signed(c.Gross, "Source surcharge gross")
		charges = append(charges, c)
		seen[c.SourceID] = true
	}
	if len(seen) != len(charges) {
		throw("Duplicate source surcharge")
	}
	sourceTax := sumOf(charges, func(c *SourceCharge) int64 { return c.Gross - c.Net })
	adjustmentTax := sum(scalarTax, sourceTax)

	out := &StackTotals{PricingProfile: PricingProfile, Lines: []LineTotals{}, ShippingTotal: shipping, PointsDiscount: points, Coupons: []CouponStatus{},
		Applied: []AppliedPromotion{}, LineSnapshots: []LineSnapshot{}, ResolvedPromotions: s.promotions, RetainedShippingFinal: retained}
	for _, c := range s.codes {
		out.Coupons = append(out.Coupons, s.couponStatus(c))
	}
	out.SelectedCredit = s.selectedCredit()
	out.Subtotal = pick(in.PricesIncludeTax, before)
	out.DiscountTotal = out.Subtotal - pick(in.PricesIncludeTax, final)
	for _, l := range s.lines {
		f := l.facts()
		original := l.in.UnitListPrice * l.in.Quantity
		total := f.net
		if l.in.PriceIncludesTax {
			total = f.gross
		}
		out.Lines = append(out.Lines, LineTotals{l.in.UnitListPrice, l.in.Quantity, original, original - total, total})
		out.LineSnapshots = append(out.LineSnapshots, LineSnapshot{l.in.Key, l.in.Quantity, f.unitGross, f.net, f.gross, sum(l.adjustments...), max(l.in.PlacedQuantity, l.in.Quantity)})
	}
	out.TaxTotal = sum(final.Gross-final.Net, shipGross-shipNet, adjustmentTax)
	if in.RetainedShipping != nil || len(charges) > 0 {
		extra := adjustmentTax
		if in.PricesIncludeTax {
			extra = sourceTax
		}
		out.GrandTotal = sum(final.Gross, shipGross, adjustmentTotal, extra)
	} else {
		extra := adjustmentTax
		if in.PricesIncludeTax {
			extra = 0
		}
		out.GrandTotal = max(0, sum(final.Gross, shipGross, adjustmentTotal, extra))
	}
	if in.Adjustments != nil {
		out.AdjustmentTotal = &adjustmentTotal
	}
	for _, e := range s.applied {
		out.Applied = append(out.Applied, *e)
	}
	hashed := *in
	hashed.CouponCodes = s.codes
	out.QuoteHash = quoteHash(&hashed, out)
	return out
}

func (s *stack) couponStatus(code string) CouponStatus {
	matches := s.withCode(code)
	if len(matches) != 1 {
		reason := "Coupon unavailable"
		if len(matches) > 1 {
			reason = "Ambiguous coupon code"
		}
		return CouponStatus{Code: code, Reason: reason}
	}
	p := matches[0]
	var discount int64
	if e := s.entry(p.ID); e != nil {
		discount = -e.Amount
	}
	st := CouponStatus{Code: code, PromotionID: &p.ID, Kind: p.Kind, Applied: s.accepted[p.ID], AppliedAmount: &discount}
	if p.Credit != nil {
		remaining := max(0, p.Credit.AvailableCents-discount)
		st.AvailableAmount, st.RemainingAmount = &p.Credit.AvailableCents, &remaining
	}
	if !st.Applied {
		if st.Reason = s.reasons[p.ID]; st.Reason == "" {
			st.Reason = "Promotion not applicable"
		}
	}
	return st
}

func (s *stack) selectedCredit() *SelectedCredit {
	var p *ResolvedPromotion
	for _, c := range s.codes {
		for _, m := range s.withCode(c) {
			if m.Kind == "account_credit" && p == nil {
				p = m
			}
		}
	}
	if p == nil {
		return nil
	}
	e := s.entry(p.ID)
	if e == nil {
		return nil
	}
	debit := -sumOf(e.LineAllocations, func(a LineAllocation) int64 {
		if s.in.PricesIncludeTax {
			return a.SourceDiscountAmountWithTax
		}
		return a.SourceDiscountAmount
	})
	if debit < 1 || debit > p.Credit.AvailableCents {
		throwErr(&StackError{"CREDIT_AMOUNT_CHANGED", "Credit amount changed; remove & reapply coupon"})
	}
	out := &SelectedCredit{AccountID: p.Credit.AccountID, PromotionID: p.ID, AppliedAmount: debit, Allocation: map[string][]int64{}}
	var total []int64
	for _, l := range s.lines {
		purchased := max(l.in.PlacedQuantity, l.in.Quantity)
		units := make([]int64, purchased)
		for _, a := range e.LineAllocations {
			if a.LineKey != l.in.Key || a.SourceAdjustmentAmount == 0 {
				continue
			}
			if int64(len(a.SourceUnits)) != purchased || slices.ContainsFunc(a.SourceUnits, func(u int64) bool { return u > 0 }) {
				throwErr(&StackError{"CREDIT_ALLOCATION_INVALID", "Credit unit allocation unavailable"})
			}
			for i, u := range a.SourceUnits {
				units[i] = -u
			}
		}
		out.Allocation[l.in.Key] = units
		total = append(total, units...)
	}
	if sum(total...) != debit {
		throwErr(&StackError{"CREDIT_ALLOCATION_INVALID", "Credit allocation does not match source debit"})
	}
	return out
}
