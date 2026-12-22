package sezzle

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type Money struct {
	Cents    int64  `json:"amount_in_cents"`
	Currency string `json:"currency"`
}

// loose is a text of Sezzle's. Anything that is not a string reads as "", which no check accepts.
type loose string

func (l *loose) UnmarshalJSON(b []byte) error {
	var s *string
	if json.Unmarshal(b, &s) == nil && s != nil {
		*l = loose(*s)
	}
	return nil
}

// truthy is a flag of Sezzle's, read as the source reads it.
type truthy bool

func (t *truthy) UnmarshalJSON(b []byte) error {
	var f float64
	*t = truthy(!slices.Contains([]string{"null", "false", `""`}, string(b)) && !(json.Unmarshal(b, &f) == nil && f == 0))
	return nil
}

// amount is money as Sezzle states it. ok is false unless it is a whole, safe number of cents.
type amount struct {
	Money
	ok bool
}

func (a *amount) UnmarshalJSON(b []byte) error {
	var raw struct {
		Cents    json.RawMessage `json:"amount_in_cents"`
		Currency loose           `json:"currency"`
	}
	if json.Unmarshal(b, &raw) != nil {
		return nil // not an object: no amount
	}
	a.Currency = string(raw.Currency)
	var f *float64
	if json.Unmarshal(raw.Cents, &f) == nil && f != nil {
		a.Cents, a.ok = jsnum.SafeInteger(*f)
	}
	return nil
}

func (a amount) is(want Money) bool { return a.ok && a.Money == want }

// Event is one capture, refund or release.
type Event struct {
	UUID   loose  `json:"uuid"`
	Amount amount `json:"amount"`
	raw    json.RawMessage
}

func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	if err := json.Unmarshal(b, (*plain)(e)); err != nil {
		return err
	}
	e.raw = bytes.Clone(b)
	return nil
}

type authorization struct {
	Approved   truthy   `json:"approved"`
	Expiration loose    `json:"expiration"`
	Captures   []*Event `json:"captures"`
	Refunds    []*Event `json:"refunds"`
	Releases   []*Event `json:"releases"`
}

func (a authorization) rawRefunds() []json.RawMessage {
	out := []json.RawMessage{}
	for _, r := range a.Refunds {
		if r == nil {
			out = append(out, json.RawMessage("null"))
		} else {
			out = append(out, r.raw)
		}
	}
	return out
}

// Order is a Sezzle order as a GET returns it.
type Order struct {
	UUID           loose           `json:"uuid"`
	ReferenceID    loose           `json:"reference_id"` // the attempt's id, sent when the session was opened
	Amount         amount          `json:"order_amount"`
	CheckoutStatus loose           `json:"checkout_status"`
	Authorization  authorization   `json:"authorization"`
	Dispute        json.RawMessage `json:"dispute"`
}

func (o *Order) UnmarshalJSON(b []byte) error {
	type plain Order
	if err := json.Unmarshal(b, (*plain)(o)); err != nil {
		return err
	}
	if slices.Contains(o.Authorization.Captures, nil) {
		return ErrUnreadable
	}
	return nil
}

// Matches reports whether this is the order of the attempt with that reference, for exactly that amount.
func (o *Order) Matches(reference string, want Money) bool {
	return string(o.ReferenceID) == reference && o.Amount.is(want)
}

func (o *Order) Approved() bool { return bool(o.Authorization.Approved) }

// refused is a checkout that Sezzle or the shopper ended. It holds no money.
func (o *Order) refused() bool { return o.CheckoutStatus == "denied" || o.CheckoutStatus == "deleted" }

func (o *Order) disputed() bool {
	var d struct {
		ID truthy `json:"id"`
	}
	return json.Unmarshal(o.Dispute, &d) == nil && bool(d.ID)
}

// Untouched reports that nothing was captured, refunded, released or disputed yet.
func (o *Order) Untouched() bool {
	a := o.Authorization
	return len(a.Captures) == 0 && len(a.Refunds) == 0 && len(a.Releases) == 0 && !o.disputed()
}

// fullyReleased reports that the whole authorisation was given back and no money moved.
func (o *Order) fullyReleased(want Money) bool {
	a := o.Authorization
	if len(a.Captures) > 0 || len(a.Refunds) > 0 || o.disputed() {
		return false
	}
	var total int64
	for _, r := range a.Releases {
		if r == nil || !r.Amount.ok || r.Amount.Cents <= 0 || r.Amount.Currency != want.Currency {
			return false
		}
		total += r.Amount.Cents
	}
	return len(a.Releases) > 0 && total == want.Cents
}

// Expired reports an authorisation that can no longer be captured. One without a readable date has not expired.
func (o *Order) Expired(now time.Time) bool {
	at, ok := parseTime(string(o.Authorization.Expiration))
	return o.Approved() && ok && at.Before(now)
}

// captured adds the captures up. valid is false when one is not a distinct, whole amount in the currency.
func (o *Order) captured(currency string) (total int64, refs []string, valid bool) {
	refs = []string{}
	for _, c := range o.Authorization.Captures {
		ref := string(c.UUID)
		if ref == "" || slices.Contains(refs, ref) || !c.Amount.ok || c.Amount.Cents < 0 || c.Amount.Currency != currency {
			return 0, nil, false
		}
		refs = append(refs, ref)
		total += c.Amount.Cents
	}
	return total, refs, true
}

// Status is the provider status stored on the attempt. "captured" is only an exact capture that nothing took back, and
// whatever does not add up is "unresolved:<reason>", which never counts as final.
func (o *Order) Status(want Money, now time.Time) string {
	captured, _, valid := o.captured(want.Currency)
	switch {
	case !valid:
		return "unresolved:invalid_capture"
	case o.disputed() || len(o.Authorization.Refunds) > 0:
		return "unresolved:refund_or_dispute"
	case captured != 0 && captured != want.Cents:
		return "unresolved:partial_or_excess_capture"
	case captured != 0:
		return "captured"
	case o.refused():
		return "declined"
	case o.Expired(now):
		return "unresolved:authorization_expired"
	case o.Approved():
		return "held"
	}
	return "open"
}

// Refund is one refund Sezzle made.
type Refund struct {
	ID string
	Money
}

// Refunds lists the refunds that name an id and a positive amount. currency "" accepts any.
func (o *Order) Refunds(currency string) []Refund {
	var out []Refund
	for _, r := range o.Authorization.Refunds {
		if r != nil && r.UUID != "" && r.Amount.ok && r.Amount.Cents > 0 && (currency == "" || r.Amount.Currency == currency) {
			out = append(out, Refund{string(r.UUID), r.Amount.Money})
		}
	}
	return out
}

var (
	ErrRefundAmount    = errors.New("Bound provider refund amount does not match the reservation")
	ErrAmbiguousRefund = errors.New("Ambiguous provider refunds — bind the provider reference explicitly")
)

// FindRefund looks for the refund a reservation of want asked for: the one it is bound to, or the only one of that amount
// that no other row claims. Pending means that it is not there.
func (o *Order) FindRefund(want Money, bound string, claimed map[string]bool) (gateway.RefundResult, error) {
	var free []string
	for _, r := range o.Authorization.Refunds {
		if r == nil || r.UUID == "" {
			continue
		}
		id := string(r.UUID)
		switch {
		case bound != "" && id == bound:
			if !r.Amount.is(want) {
				return gateway.RefundResult{}, ErrRefundAmount
			}
			return gateway.RefundResult{State: gateway.Settled, ProviderRef: &id}, nil
		case bound == "" && !claimed[id] && r.Amount.is(want):
			free = append(free, id)
		}
	}
	switch {
	case bound != "":
		return gateway.RefundResult{State: gateway.Pending, ProviderRef: &bound}, nil
	case len(free) > 1:
		return gateway.RefundResult{}, ErrAmbiguousRefund
	case len(free) == 1:
		return gateway.RefundResult{State: gateway.Settled, ProviderRef: &free[0]}, nil
	}
	return gateway.RefundResult{State: gateway.Pending}, nil
}

func orNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// isoTime is what Sezzle sends. A date alone is midnight UTC; a time without a zone would be the server's local time in
// the source, which runs in UTC.
var isoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\d(T\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:\d\d)?)?$`)

func parseTime(s string) (time.Time, bool) {
	if !isoTime.MatchString(s) {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
