package refunds

import (
	"encoding/json"
	"errors"
	"math"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// basis is what one unit of a line is worth in cash. The zero value is the old generic rule, which divides the line total;
// it is never proof enough for an order paid with store credit.
type basis struct {
	known bool
	flat  int64
	units []int64 // per unit, when the order's snapshot knows each one
}

func pricing(o *order, lines []line, evidence *credit.Evidence) (*money.CurrentOrderPricing, error) {
	c := money.CurrentPricingContext{SnapshotContext: money.SnapshotContext{Currency: o.currency, OrderLines: quantities(lines), Mode: "refund"}}
	raw := o.pricingSnapshot
	if evidence != nil {
		c.Evidence, c.Sources = &evidence.CreditEvidence, evidence.Sources
		if len(raw) == 0 || string(raw) == "null" {
			raw = evidence.ImportedOrigin
		}
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	return money.ReadCurrentOrderPricingSnapshot(raw, c)
}

// unitBases reads the order's own snapshot, which governs every line. Only an order without one falls back to the facts an
// import kept on the line.
func unitBases(o *order, lines []line, evidence *credit.Evidence) (map[string]basis, error) {
	p, err := pricing(o, lines, evidence)
	if err != nil {
		return nil, err
	}
	out := map[string]basis{}
	if p == nil {
		for _, l := range lines {
			if out[l.id], err = importedBasis(l.metadata); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	head := fields(p.Snapshot)
	if string(head["version"]) == "2" || head["kind"] != nil {
		for id, units := range p.SourceRefundUnits {
			b := basis{known: true, units: []int64{}}
			for _, u := range units {
				b.units = append(b.units, u.CashRefundGross)
			}
			out[id] = b
		}
		return out, nil
	}
	for _, l := range p.Lines {
		out[l.OrderLineID] = basis{known: true, flat: l.ProratedUnitPriceWithTax}
	}
	return out, nil
}

// importedBasis is Vendure's prorated unit price with tax, from the facts retained on an imported line.
func importedBasis(metadata json.RawMessage) (basis, error) {
	raw, ok := fields(metadata)["vendure"]
	if !ok {
		return basis{}, nil
	}
	bad := errors.New("Imported refund unit requires complete source money facts")
	var v struct {
		Quantity, PlacedQuantity, ListPrice *float64
		ListPriceIncludesTax                *bool
		Adjustments                         []struct{ Amount *float64 }
		TaxLines                            []struct{ TaxRate *float64 }
	}
	cents := func(f *float64) bool {
		if f == nil {
			return false
		}
		n, ok := jsnum.SafeInteger(*f)
		return ok && isCents(n)
	}
	if json.Unmarshal(raw, &v) != nil || !cents(v.Quantity) || !cents(v.PlacedQuantity) || !cents(v.ListPrice) || v.ListPriceIncludesTax == nil || v.Adjustments == nil || v.TaxLines == nil {
		return basis{}, bad
	}
	rate, perUnit := 0.0, 0.0
	for _, t := range v.TaxLines {
		if t.TaxRate == nil || *t.TaxRate < 0 {
			return basis{}, bad
		}
		rate += *t.TaxRate
	}
	placed := max(*v.Quantity, *v.PlacedQuantity)
	for _, a := range v.Adjustments {
		if a.Amount == nil {
			return basis{}, bad
		}
		if *v.Quantity > 0 {
			perUnit += *a.Amount / placed // each adjustment is divided on its own, as Vendure does
		}
	}
	unit := 0.0
	if *v.PlacedQuantity > 0 {
		unit = *v.ListPrice + perUnit
		if !*v.ListPriceIncludesTax {
			unit = float64(unit * ((100 + rate) / 100))
		}
		unit = jsnum.Round(unit)
	}
	n, ok := jsnum.SafeInteger(unit)
	if !ok || !isCents(n) {
		return basis{}, errors.New("Imported refund unit is outside integer cents")
	}
	return basis{known: true, flat: n}, nil
}

// cashAmount is what quantity units of l give back in cash.
func cashAmount(l *line, quantity int64, b basis, creditBearing bool) (int64, error) {
	var amount float64
	switch {
	case !b.known && creditBearing:
		return 0, errors.New("Credit merchandise requires a proven refund unit")
	case !b.known:
		each := float64(l.unitPrice)
		if l.quantity != 0 {
			each = float64(l.total) / float64(l.quantity)
		}
		amount = jsnum.Round(float64(each * float64(quantity)))
	case b.units != nil:
		if int64(len(b.units)) < quantity {
			return 0, errors.New("Refund line amount is outside integer cents")
		}
		for _, v := range b.units[:max(0, quantity)] {
			amount += float64(v)
		}
	default:
		amount = float64(b.flat) * float64(quantity)
	}
	n, ok := jsnum.SafeInteger(amount)
	if !ok || math.IsNaN(amount) || !isCents(n) {
		return 0, errors.New("Refund line amount is outside integer cents")
	}
	return n, nil
}

// refundableQuantity is what was sold: an imported line keeps the quantity originally placed beside a lowered one.
func refundableQuantity(l *line) int64 {
	var v *float64
	if json.Unmarshal(fields(fields(l.metadata)["vendure"])["placedQuantity"], &v) == nil && v != nil {
		if n, ok := jsnum.SafeInteger(*v); ok {
			return max(l.quantity, n)
		}
	}
	return l.quantity
}

// selection says which units of an order paid with credit can still be returned.
type selection struct {
	funding   money.CreditFundingState
	pricing   *money.CurrentOrderPricing
	indexes   map[string][]*int64
	unitIDs   map[string][]string
	available map[string][]int64
}

func selectUnits(o *order, lines []line, e *credit.Evidence) (*selection, error) {
	f, err := money.ReadCreditFundingState(&e.CreditEvidence)
	if err != nil {
		return nil, err
	}
	p, err := pricing(o, lines, e)
	if err != nil {
		return nil, err
	}
	s := &selection{funding: f, pricing: p, indexes: map[string][]*int64{}, unitIDs: map[string][]string{}, available: map[string][]int64{}}
	used := map[string]bool{}
	version := ""
	if p != nil {
		version = string(fields(p.Snapshot)["version"])
		for id, units := range p.SourceRefundUnits {
			s.indexes[id], s.unitIDs[id] = []*int64{}, []string{}
			for _, u := range units {
				s.indexes[id], s.unitIDs[id] = append(s.indexes[id], u.OriginalIndex), append(s.unitIDs[id], u.UnitID)
			}
		}
		for _, id := range slices.Concat(p.ConsumedSourceUnitIDs, p.ReservedSourceUnitIDs) {
			used[id] = true
		}
	} else {
		for id, units := range f.Remaining {
			for i := range units {
				n := int64(i)
				s.indexes[id], s.unitIDs[id] = append(s.indexes[id], &n), append(s.unitIDs[id], originalUnitID(e.Redemption.ID, id, n))
			}
		}
	}
	for id, indexes := range s.indexes {
		for position, i := range indexes {
			if i != nil && isReturned(&f, id, *i) {
				used[s.unitIDs[id][position]] = true
			}
		}
	}
	for _, r := range e.Refunds {
		if r.State == "Failed" || len(r.Lines) == 0 || p != nil && slices.Contains(p.AdmittedLegacyRefundIDs, r.ID) {
			continue
		}
		frozen, err := readUnitReturns(r.Metadata)
		if err != nil {
			return nil, err
		}
		if frozen != nil {
			if frozen.RedemptionID != e.Redemption.ID {
				return nil, errors.New("Refund reservation redemption differs")
			}
			for _, l := range frozen.Lines {
				for i, position := range l.Positions {
					id := ""
					switch {
					case frozen.Version == 2:
						id = l.UnitIDs[i]
					case l.OriginalIndexes[i] != nil:
						id = originalUnitID(e.Redemption.ID, l.OrderLineID, *l.OriginalIndexes[i])
					default:
						snapshot := o.pricingSnapshot
						if p != nil {
							snapshot = p.Snapshot
						}
						d, err := digest(snapshot)
						if err != nil {
							return nil, err
						}
						if ids := s.unitIDs[l.OrderLineID]; frozen.SnapshotDigest == d && position < int64(len(ids)) {
							id = ids[position]
						}
					}
					if id == "" {
						return nil, errors.New("Legacy unfunded reservation lacks durable unit identity")
					}
					used[id] = true
				}
			}
			continue
		}
		if r.State == "Settled" && !slices.ContainsFunc(r.Lines, func(l money.CreditRefundLine) bool {
			posted := 0
			whole := false
			for _, h := range e.History {
				if deref(h.RefundID) == r.ID && deref(h.OrderLineID) == l.OrderLineID {
					posted++
					whole = h.Quantity != nil && *h.Quantity == l.Quantity
				}
			}
			return posted != 1 || !whole
		}) {
			continue // its units are in the funding history already
		}
		if version == "2" {
			return nil, errors.New("Edited credit refund requires frozen unit identity")
		}
		for _, l := range r.Lines {
			ids := s.unitIDs[l.OrderLineID]
			if ids == nil {
				return nil, errors.New("Legacy reservation line lacks funding identity")
			}
			left := l.Quantity
			for _, id := range ids {
				if left > 0 && !used[id] {
					used[id] = true
					left--
				}
			}
			if left > 0 {
				return nil, errors.New("Legacy reservation exceeds available units")
			}
		}
	}
	for id, ids := range s.unitIDs {
		s.available[id] = []int64{}
		for position, unit := range ids {
			if !used[unit] {
				s.available[id] = append(s.available[id], int64(position))
			}
		}
	}
	return s, nil
}

// freeze picks the units each selected line gives back and records their identity and economics.
func (s *selection) freeze(o *order, redemptionID string, selected []Line) (*unitReturns, error) {
	u := &unitReturns{Version: 1, RedemptionID: redemptionID}
	snapshot := o.pricingSnapshot
	if s.pricing != nil {
		u.Version, u.SnapshotHash, snapshot = 2, s.pricing.QuoteHash, s.pricing.Snapshot
	}
	var err error
	if u.SnapshotDigest, err = digest(snapshot); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, l := range selected {
		if seen[l.OrderLineID] {
			return nil, errors.New("Selected refund repeats current line")
		}
		seen[l.OrderLineID] = true
		indexes, ids := s.indexes[l.OrderLineID], s.unitIDs[l.OrderLineID]
		if indexes == nil || ids == nil || l.Quantity < 1 {
			return nil, errors.New("Selected line lacks current funding identity")
		}
		if int64(len(s.available[l.OrderLineID])) < l.Quantity {
			return nil, errors.New("Selected credit units already reserved")
		}
		r := unitReturn{OrderLineID: l.OrderLineID, Positions: slices.Clone(s.available[l.OrderLineID][:l.Quantity])}
		present := []string{}
		for _, p := range r.Positions {
			cents := int64(0)
			if i := indexes[p]; i != nil {
				remaining := s.funding.Remaining[l.OrderLineID]
				if *i >= int64(len(remaining)) {
					return nil, errors.New("Selected line lacks current funding identity")
				}
				cents = remaining[*i]
			}
			r.OriginalIndexes, r.CreditCents = append(r.OriginalIndexes, indexes[p]), append(r.CreditCents, cents)
			if s.pricing != nil {
				unit := s.pricing.SourceRefundUnits[l.OrderLineID][p]
				r.UnitIDs = append(r.UnitIDs, ids[p])
				r.UnitEconomics = append(r.UnitEconomics, economics{unit.Net, unit.Gross, unit.CashRefundGross})
				if unit.Present {
					present = append(present, ids[p])
				}
			}
		}
		if s.pricing != nil {
			r.PresentUnitIDs = &present
		}
		u.Lines = append(u.Lines, r)
	}
	if u.RequestDigest, err = digest(u); err != nil {
		return nil, err
	}
	return u, nil
}

// proveCreditReturn allows a refund of no cash: every selected unit must be proven to have carried store credit.
func proveCreditReturn(e *credit.Evidence, selected []Line, u *unitReturns) error {
	if len(selected) == 0 {
		return errors.New("Posted credit redemption with selected merchandise links required")
	}
	f, err := money.ReadCreditFundingState(&e.CreditEvidence)
	if err != nil {
		return err
	}
	for _, l := range selected {
		var indexes []*int64
		if r := u.line(l.OrderLineID); r != nil {
			indexes = r.OriginalIndexes
		} else {
			indexes = openUnits(&f, l.OrderLineID, l.Quantity)
		}
		if l.Quantity < 1 || int64(len(indexes)) != l.Quantity {
			return errors.New("Selected merchandise lacks proven credit unit identities")
		}
		if _, err := money.PlanManualCreditReturn(&e.CreditEvidence, "refund-proof", l.OrderLineID, indexes); err != nil {
			return err
		}
	}
	return nil
}
