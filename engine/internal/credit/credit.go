// Package credit is the monetary coupon: an account with a balance in cents, spent through a promotion code. An order
// reserves an amount at payment preparation, redeems it when the payment settles and releases it when it is cancelled.
//
// Everything runs on the caller's transaction. Order rows are locked before account rows, and the account row lock
// serialises every balance change and every hold calculation. Holds never expire by themselves.
package credit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// MaxCents is the largest amount an account or an entry can hold.
const MaxCents = math.MaxInt32

// Code is a closed set. It is safe to log; a message never names a coupon, an address or a query.
type Code string

const (
	InvalidInput Code = "invalid_input"
	Missing      Code = "missing"
	Unavailable  Code = "unavailable"
	Conflict     Code = "conflict"
	Allocated    Code = "allocation"
	Invariant    Code = "invariant"
)

type Error struct {
	Code    Code
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(code Code, format string, args ...any) error {
	return &Error{code, fmt.Sprintf(format, args...)}
}

// Account is one account_credit row.
type Account struct {
	ID              string `json:"id"`
	StoreID         string `json:"storeId"`
	PromotionID     string `json:"promotionId"`
	Currency        string `json:"currency"`
	EmailNormalized string `json:"emailNormalized"` // whom it was issued to; never a condition for spending it
	IssuanceKey     string `json:"issuanceKey"`
	InitialAmount   int64  `json:"initialAmount"`
	Balance         int64  `json:"balance"`
	Disabled        bool   `json:"disabled"`
	// The Source fields are the imported originals, kept unchanged.
	SourceKey             *string   `json:"sourceKey"`
	SourceID              *string   `json:"sourceId"`
	SourceDigest          *string   `json:"sourceDigest"`
	SourceRecord          *string   `json:"sourceRecord"`
	SourcePromotionRecord *string   `json:"sourcePromotionRecord"`
	SourceCreatedAt       *string   `json:"sourceCreatedAt"`
	SourceUpdatedAt       *string   `json:"sourceUpdatedAt"`
	CreatedAt             time.Time `json:"createdAt"`
	UpdatedAt             time.Time `json:"updatedAt"`
}

type Kind string

const (
	KindIssue   Kind = "ISSUE"
	KindAdjust  Kind = "ADJUST"
	KindDisable Kind = "DISABLE"
	KindEnable  Kind = "ENABLE"
	KindReserve Kind = "RESERVE"
	KindRelease Kind = "RELEASE"
	KindRedeem  Kind = "REDEEM"
	KindRestore Kind = "RESTORE"
)

type Status string

const (
	StatusPending Status = "PENDING" // only a RESERVE: the amount is held, not spent
	StatusPosted  Status = "POSTED"
	StatusVoid    Status = "VOID"
)

// Entry is one account_credit_transaction row.
type Entry struct {
	ID                    string          `json:"id"`
	StoreID               string          `json:"storeId"`
	AccountCreditID       string          `json:"accountCreditId"`
	Kind                  Kind            `json:"kind"`
	Status                Status          `json:"status"`
	Amount                int64           `json:"amount"`
	Delta                 int64           `json:"delta"`
	BalanceAfter          *int64          `json:"balanceAfter"`
	RelatedTransactionID  *string         `json:"relatedTransactionId"`
	IdempotencyKey        string          `json:"idempotencyKey"`
	Reason                *string         `json:"reason"`
	Actor                 *string         `json:"actor"`
	OrderID               *string         `json:"orderId"`
	OrderCode             *string         `json:"orderCode"`
	RefundID              *string         `json:"refundId"`
	OrderLineID           *string         `json:"orderLineId"`
	SourceOrderID         *string         `json:"sourceOrderId"`
	SourceRefundID        *string         `json:"sourceRefundId"`
	SourceOrderLineID     *string         `json:"sourceOrderLineId"`
	Quantity              *int64          `json:"quantity"`
	Allocation            *string         `json:"allocation"` // the text as first written, key order included
	OperationalAllocation json.RawMessage `json:"operationalAllocation"`
	SourceKey             *string         `json:"sourceKey"`
	SourceID              *string         `json:"sourceId"`
	SourceDigest          *string         `json:"sourceDigest"`
	SourceRecord          *string         `json:"sourceRecord"`
	SourceCreatedAt       *string         `json:"sourceCreatedAt"`
	SourceUpdatedAt       *string         `json:"sourceUpdatedAt"`
	CreatedAt             time.Time       `json:"createdAt"`
	UpdatedAt             time.Time       `json:"updatedAt"`
}

// LineUnits is the credit spent on each unit of one order line, in cents.
type LineUnits struct {
	OrderLineID string
	Cents       []int64
}

// Allocation is a list, not a map, because the redemption row keeps the text of the object with its keys in order.
type Allocation []LineUnits

// ParseAllocation reads the object an accepted pricing snapshot holds, keeping its key order.
func ParseAllocation(raw json.RawMessage) (Allocation, error) {
	bad := fail(Allocated, "Credit allocation must cover exactly the purchased lines")
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, bad
	}
	out := Allocation{}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, bad
		}
		var units []int64
		if d.Decode(&units) != nil || units == nil {
			return nil, fail(Allocated, "Credit unit allocation missing at settlement")
		}
		out = append(out, LineUnits{key.(string), units})
	}
	return out, nil
}

func (a Allocation) MarshalJSON() ([]byte, error) {
	b := []byte{'{'}
	for i, l := range a {
		if i > 0 {
			b = append(b, ',')
		}
		k, err := jsonx.Marshal(l.OrderLineID)
		if err != nil {
			return nil, err
		}
		cents := l.Cents
		if cents == nil {
			cents = []int64{}
		}
		v, err := jsonx.Marshal(cents)
		if err != nil {
			return nil, err
		}
		b = append(append(append(b, k...), ':'), v...)
	}
	return append(b, '}'), nil
}

func (a Allocation) units(lineID string) ([]int64, bool) {
	for _, l := range a {
		if l.OrderLineID == lineID {
			return l.Cents, true
		}
	}
	return nil, false
}

func cents(v int64, label string, positive bool) error {
	low, word := int64(0), "nonnegative"
	if positive {
		low, word = 1, "positive"
	}
	if v < low || v > MaxCents {
		return fail(InvalidInput, "%s must fit %s integer cents", label, word)
	}
	return nil
}

var emailShape = regexp.MustCompile(`^[^` + space + `@]+@[^` + space + `@]+\.[^` + space + `@]+$`)

const space = `\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

func normalizeEmail(email string) (string, error) {
	n := jsnum.Lower(jsnum.Trim(email))
	if jsnum.Len(n) > 320 || !emailShape.MatchString(n) {
		return "", fail(InvalidInput, "Valid issuance email required")
	}
	return n, nil
}

type hold struct {
	amount  int64
	orderID *string
}

// availableCredit is the balance less every hold except the one of exceptOrder ("" excepts none).
func availableCredit(balance int64, holds []hold, exceptOrder string) (int64, error) {
	if err := cents(balance, "Balance", false); err != nil {
		return 0, err
	}
	var held int64
	for _, h := range holds {
		if err := cents(h.amount, "Hold", false); err != nil {
			return 0, err
		}
		if exceptOrder != "" && h.orderID != nil && *h.orderID == exceptOrder {
			continue
		}
		held += h.amount
	}
	if held > balance {
		return 0, fail(Invariant, "Pending holds exceed balance")
	}
	return balance - held, nil
}

type billedLine struct {
	id       string
	quantity int64
}

// validateAllocation requires exact cents for every purchased unit. A refund later returns these numbers; it never
// recomputes them in proportion.
func validateAllocation(a Allocation, lines []billedLine, applied int64) error {
	if err := cents(applied, "Applied amount", false); err != nil {
		return err
	}
	if a == nil || len(a) != len(lines) {
		return fail(Allocated, "Credit allocation must cover exactly the purchased lines")
	}
	var total int64
	for _, l := range lines {
		units, ok := a.units(l.id)
		if !ok || l.quantity < 1 || int64(len(units)) != l.quantity {
			return fail(Allocated, "Credit unit allocation missing at settlement")
		}
		for _, c := range units {
			if err := cents(c, "Unit allocation", false); err != nil {
				return err
			}
			if total += c; total > MaxCents {
				return fail(Allocated, "Credit allocation overflow")
			}
		}
	}
	if total != applied {
		return fail(Allocated, "Credit allocation does not match redemption")
	}
	return nil
}

func equalAllocation(stored json.RawMessage, b Allocation) bool {
	var a map[string][]int64
	if len(stored) == 0 || b == nil || json.Unmarshal(stored, &a) != nil || a == nil || len(a) != len(b) {
		return false
	}
	for _, l := range b {
		units, ok := a[l.OrderLineID]
		if !ok || units == nil || len(units) != len(l.Cents) {
			return false
		}
		for i := range units {
			if units[i] != l.Cents[i] {
				return false
			}
		}
	}
	return true
}
