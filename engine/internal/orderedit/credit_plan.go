package orderedit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// An order paid with credit keeps, through any edit, the cents each surviving unit was paid with. New units never
// receive credit; a unit that leaves or becomes cheaper gives its excess back to the account.

// creditMaterial is an edited credited order priced for one edit id.
type creditMaterial struct {
	ordinary  *money.OrderPricingSnapshot
	indexes   map[string][]*int64 // by line id, the redeemed unit each position holds; nil for a new unit
	unitFacts map[string]money.OrdinaryUnitFact
	unitIDs   map[string][]string
	targets   []money.FundingTargetLine
	funding   *money.EditFundingPlan
	pricing   json.RawMessage
	lineage   money.CreditLineage
	priced    pricedCredit
}

type pricedCredit struct {
	Totals money.MoneyTotals `json:"totals"`
	Lines  []struct {
		OrderLineID string `json:"orderLineId"`
		LineNet     int64  `json:"lineNet"`
		LineGross   int64  `json:"lineGross"`
	} `json:"lines"`
	Credit struct {
		PromotionID string                     `json:"promotionId"`
		Allocation  map[string]json.RawMessage `json:"allocation"`
		Custody     json.RawMessage            `json:"sourceCustodyAllocation"`
	} `json:"credit"`
	Lineage       money.CreditLineage        `json:"lineage"`
	UnitEconomics map[string]json.RawMessage `json:"unitEconomics"`
	SourceCustody json.RawMessage            `json:"sourceCustody"`
}

type creditPlan struct {
	*creditMaterial
	origin json.RawMessage
	code   string
}

// logicalID names something that has no row yet the same way in every preview.
func logicalID(key string) string {
	d := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(d[:])
	return h[:8] + "-" + h[8:12] + "-5" + h[13:16] + "-a" + h[17:20] + "-" + h[20:32]
}

func (p *planner) keepCredit() error {
	ids := map[string]string{}
	for _, l := range p.working.Lines {
		ids[l.Key] = or(l.ID, logicalID("edit-preview:"+p.order.ID+":"+l.Key))
	}
	p.credit = &creditPlan{origin: p.origin(), code: *p.creditTag}
	m, err := p.materialize(logicalID("edit-preview:"+p.order.ID), ids)
	if err != nil {
		if errors.As(err, new(*Error)) {
			return err
		}
		return &credit.ProofError{Err: err} // it reads nothing from the database
	}
	p.credit.creditMaterial, p.totals = m, m.priced.Totals
	for i := range p.perLine {
		l := &p.perLine[i]
		for _, x := range m.priced.Lines {
			if x.OrderLineID == ids[l.Key] {
				l.LineDiscount, l.LineTax, l.LineTotal = l.LineSubtotal-x.LineNet, x.LineGross-x.LineNet, x.LineGross
			}
		}
	}
	return nil
}

func (p *planner) materialize(editID string, lineIDs map[string]string) (*creditMaterial, error) {
	current := p.snapshot
	m := &creditMaterial{indexes: map[string][]*int64{}, unitIDs: map[string][]string{}, unitFacts: map[string]money.OrdinaryUnitFact{}}
	var err error
	if m.ordinary, err = money.BuildOrderPricingSnapshot(p.stack.Input, p.stack.Result, lineIDs); err != nil {
		return nil, err
	}
	consumed := map[string][]int64{}
	for _, l := range p.working.Lines {
		id := lineIDs[l.Key]
		var prior []*int64
		var used, positions []int64
		if l.ID != nil {
			prior, used = current.OriginalUnitIndexes[*l.ID], current.ConsumedPositions[*l.ID]
		}
		if l.repointed() {
			if len(used) > 0 {
				return nil, conflict("CREDIT_ALLOCATION_INVALID", "Consumed unit identities cannot be swapped.")
			}
		} else if positions, err = money.RetainedUnitPositions(int64(len(prior)), l.Quantity, l.locked(), used); err != nil {
			return nil, err
		}
		m.indexes[id], m.unitIDs[id], consumed[id] = []*int64{}, []string{}, []int64{}
		for next, at := range positions {
			m.indexes[id] = append(m.indexes[id], prior[at])
			m.unitIDs[id] = append(m.unitIDs[id], current.UnitIDs[*l.ID][at])
			if slices.Contains(used, at) {
				consumed[id] = append(consumed[id], int64(next))
			}
		}
		for n := int64(0); int64(len(m.indexes[id])) < l.Quantity; n++ {
			m.indexes[id] = append(m.indexes[id], nil)
			m.unitIDs[id] = append(m.unitIDs[id], "edit:"+editID+":"+id+":"+count(n))
		}
	}
	for _, l := range p.stack.Result.LineSnapshots {
		m.unitFacts[lineIDs[l.LineKey]] = money.OrdinaryUnitFact{SourceAdjustmentTotal: l.SourceAdjustmentTotal, SourceAdjustmentDivisor: l.SourceAdjustmentDivisor}
	}
	inclusive, err := money.CheckCreditOrigin(p.credit.origin, nil)
	if err != nil {
		return nil, err
	}
	basis := "net"
	if inclusive {
		basis = "gross"
	}
	if m.targets, err = money.CurrentCreditFundingTargets(money.FundingTargetsInput{Ordinary: m.ordinary.JSON, OriginalUnitIndexes: m.indexes, Basis: basis, OrdinaryUnitFacts: m.unitFacts, ConsumedPositions: consumed,
		SourceCustody: current.SourceCustody, LiveDetachedAllocation: current.LiveDetachedAllocation, ConsumedUnitIDs: current.ConsumedSourceUnitIDs}); err != nil {
		return nil, err
	}
	if !p.keepsCredit() {
		for _, l := range m.targets {
			for i := range l.Units {
				l.Units[i].MaximumCredit = 0
			}
		}
	}
	if m.funding, err = money.PlanEditCreditFunding(&p.evidence.CreditEvidence, editID, m.targets, nil); err != nil {
		if r := new(money.FundingRefusal); errors.As(err, &r) {
			return nil, conflict("CREDIT_ALLOCATION_INVALID", r.Message)
		}
		return nil, err
	}
	evidence := p.evidence.CreditEvidence
	evidence.History = slices.Clone(evidence.History)
	for i := range m.funding.Postings {
		posting := &m.funding.Postings[i]
		evidence.History = append(evidence.History, posting.Restoration(logicalID("account-credit:"+posting.IdempotencyKey)))
	}
	digest, err := money.CreditPricingSnapshotDigest(current.Snapshot)
	if err != nil {
		return nil, err
	}
	m.lineage = money.CreditLineage{EditID: editID, PredecessorSnapshotDigest: digest, ConsumedUnitIDs: current.ConsumedSourceUnitIDs}
	if m.pricing, err = money.BuildCurrentCreditPricingSnapshot(money.BuildCreditPricingInput{Origin: p.credit.origin, Ordinary: m.ordinary.JSON, CouponCodes: p.working.CouponCodes, Evidence: evidence, Sources: p.sources,
		OriginalUnitIndexes: m.indexes, OrdinaryUnitFacts: m.unitFacts, UnitIDs: m.unitIDs, Predecessor: current, SourceCustody: current.SourceCustody, Lineage: m.lineage}); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(m.pricing, &m.priced); err != nil {
		return nil, err
	}
	m.lineage = m.priced.Lineage // the snapshot also names the unit map it follows
	return m, nil
}

// keepsCredit is false when the edit takes the credit's own code off the order: then every cent comes back.
func (p *planner) keepsCredit() bool {
	return slices.ContainsFunc(p.working.CouponCodes, func(c string) bool { return jsnum.Lower(c) == jsnum.Lower(p.credit.code) })
}

// creditHash is the money part of what the admin accepts. It leaves out ids that change between preview and commit.
func (p *planner) creditHash() (string, error) {
	m := p.credit.creditMaterial
	funding := []map[string]any{}
	for _, l := range p.working.Lines {
		id := ""
		for _, x := range m.ordinary.Lines {
			if x.Key == l.Key {
				id = x.OrderLineID
			}
		}
		consumed := p.snapshot.ConsumedPositions[value(l.ID)]
		if consumed == nil {
			consumed = []int64{}
		}
		row := map[string]any{"key": l.Key, "indexes": m.indexes[id], "consumedPositions": consumed}
		known(row, "allocation", m.priced.Credit.Allocation[id])
		known(row, "unitEconomics", m.priced.UnitEconomics[id])
		funding = append(funding, row)
	}
	facts := map[string]any{"ordinaryHash": p.stack.AfterHash, "totals": m.priced.Totals, "funding": funding}
	known(facts, "sourceCustody", m.priced.SourceCustody)
	known(facts, "sourceCustodyAllocation", m.priced.Credit.Custody)
	return fingerprint(facts)
}

// known leaves an absent member out, as the other engine's JSON does.
func known(row map[string]any, name string, v json.RawMessage) {
	if len(v) > 0 {
		row[name] = v
	}
}
