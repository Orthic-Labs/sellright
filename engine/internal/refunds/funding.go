package refunds

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// What a refund does with the store credit of the units it returns. Package money proves what is left of the credit, unit
// by unit; this file picks units and records which ones a refund took.

func isCents(v int64) bool { return v >= 0 && v <= credit.MaxCents }

func isReturned(f *money.CreditFundingState, line string, index int64) bool {
	return slices.Contains(f.ReturnedIndexes[line], index)
}

// openUnits is the first n units of a line that were not returned.
func openUnits(f *money.CreditFundingState, line string, n int64) []*int64 {
	var out []*int64
	for i := range f.Remaining[line] {
		if index := int64(i); !isReturned(f, line, index) && int64(len(out)) < n {
			out = append(out, &index)
		}
	}
	return out
}

// planReturn is the ledger row that gives back exactly the units at indexes. A nil index is a unit an edit added, which
// never carried credit; a selection of only those posts nothing and returns nil. Package money plans the same row for a
// return made by hand: only the operation's kind and key differ.
func planReturn(e *money.CreditEvidence, refundID, lineID string, indexes []*int64) (*money.EditFundingPosting, error) {
	p, err := money.PlanManualCreditReturn(e, refundID, lineID, indexes)
	if err != nil || p == nil {
		return nil, err
	}
	p.IdempotencyKey, p.RefundID = "refund:"+refundID+":line:"+lineID, &refundID
	p.Allocation = strings.Replace(p.Allocation, `"kind":"manual_return"`, `"kind":"refund"`, 1)
	return p, nil
}

func originalUnitID(redemptionID, lineID string, index int64) string {
	return fmt.Sprintf("original:%s:%s:%d", redemptionID, lineID, index)
}

// digest is the source's stable digest: keys sorted, SHA-256 of the text.
func digest(v any) (string, error) {
	raw, ok := v.(json.RawMessage)
	if !ok {
		b, err := jsonx.Marshal(v)
		if err != nil {
			return "", err
		}
		raw = b
	}
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return money.CreditPricingSnapshotDigest(raw)
}

type economics struct {
	Net             int64 `json:"net"`
	Gross           int64 `json:"gross"`
	CashRefundGross int64 `json:"cashRefundGross"`
}

// unitReturn is the units of one line a refund froze when it was reserved.
type unitReturn struct {
	OrderLineID     string      `json:"orderLineId"`
	Positions       []int64     `json:"positions"`
	OriginalIndexes []*int64    `json:"originalIndexes"`
	CreditCents     []int64     `json:"creditCents"`
	UnitIDs         []string    `json:"unitIds,omitempty"`
	PresentUnitIDs  *[]string   `json:"presentUnitIds,omitempty"`
	UnitEconomics   []economics `json:"unitEconomics,omitempty"`
}

// unitReturns is stored in refund.metadata.creditUnitReturns. Later returns and edits read it; positions are evidence of
// that moment only, the unit ids are what stays true.
type unitReturns struct {
	Version        int64        `json:"version"`
	RedemptionID   string       `json:"redemptionId"`
	SnapshotHash   string       `json:"snapshotHash,omitempty"`
	SnapshotDigest string       `json:"snapshotDigest"`
	RequestDigest  string       `json:"requestDigest,omitempty"`
	Lines          []unitReturn `json:"lines"`
}

func (u *unitReturns) line(id string) *unitReturn {
	if u == nil {
		return nil
	}
	for i := range u.Lines {
		if u.Lines[i].OrderLineID == id {
			return &u.Lines[i]
		}
	}
	return nil
}

// readUnitReturns returns nil when the refund froze no units.
func readUnitReturns(metadata json.RawMessage) (*unitReturns, error) {
	if proven, err := money.ReadCreditUnitReturns(metadata); err != nil || proven == nil {
		return nil, err
	}
	var u unitReturns
	return &u, json.Unmarshal(fields(metadata)["creditUnitReturns"], &u)
}

// readRefundEvidence also checks that the frozen units are exactly the refund's lines.
func readRefundEvidence(metadata json.RawMessage, lines []refundLine) (*unitReturns, error) {
	u, err := readUnitReturns(metadata)
	if err != nil || u == nil {
		return nil, err
	}
	closed := len(u.Lines) == len(lines)
	for _, l := range lines {
		f := u.line(l.orderLineID)
		if f == nil || int64(len(f.Positions)) != l.quantity {
			closed = false
			break
		}
		if u.Version == 2 {
			var cash int64
			for _, e := range f.UnitEconomics {
				cash += e.CashRefundGross
			}
			closed = closed && cash == l.amount
		}
	}
	if !closed {
		return nil, errors.New("Frozen refund unit closure differs from refund lines")
	}
	return u, nil
}
