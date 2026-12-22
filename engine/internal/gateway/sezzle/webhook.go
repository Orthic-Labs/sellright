package sezzle

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// VerifySignature checks Sezzle's hex HMAC-SHA256 over the raw request body. There is no timestamp in it: a repeated
// event is recognised by its id.
func VerifySignature(body []byte, signature string, key gateway.Credential) bool {
	got, err := hex.DecodeString(signature)
	if err != nil || len(got) != sha256.Size || key == "" || !gateway.SignableBody(body) {
		return false
	}
	h := hmac.New(sha256.New, []byte(key.Reveal()))
	h.Write(body)
	return hmac.Equal(got, h.Sum(nil))
}

// Notice is a signed event, reduced to who and what it is about. It says what to look up and never what is true: money
// and status come from reading the order.
type Notice struct {
	EventID     *string // nil when Sezzle sent none
	Kind        string  // "order.captured", "dispute.merchant_input_requested", ...
	OrderID     *string
	DisputeID   *string
	ReferenceID *string
	DataType    *string
	Malformed   bool // the event's data is not an object
	Dispute     *DisputeNotice
}

// DisputeNotice holds the fields staff need, as Sezzle sent them.
type DisputeNotice struct {
	DisputeID        *string `json:"disputeId"`
	OrderID          *string `json:"orderUuid"`
	OrderReferenceID *string `json:"orderReferenceId"`
	Type             *string `json:"disputeType"`
	Status           *string `json:"disputeStatus"`
	Amount           *int64  `json:"amountInCents"`
	Currency         *string `json:"currency"`
	DueDate          *string `json:"dueDate"`
}

// Subject is the id the event is filed under.
func (n Notice) Subject() string {
	for _, id := range []*string{n.OrderID, n.DisputeID, n.EventID} {
		if id != nil {
			return *id
		}
	}
	return "unidentified"
}

// ParseNotice reads a webhook body. ok is false only for something that is not an event: one with neither an id nor a
// name. Whatever else is wrong with a signed event, it is kept for staff to look at.
func ParseNotice(body []byte) (n Notice, ok bool) {
	object := func(raw json.RawMessage) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			return nil
		}
		return m
	}
	top := object(body)
	if top == nil {
		return n, false
	}
	field := func(m map[string]json.RawMessage, names ...string) *string {
		for _, name := range names {
			var s *string
			if json.Unmarshal(m[name], &s) == nil && s != nil && jsnum.Trim(*s) != "" {
				return gateway.Ptr(gateway.SliceUTF16(jsnum.Trim(*s), 200))
			}
		}
		return nil
	}
	number := func(raw json.RawMessage) *int64 {
		var f *float64
		if json.Unmarshal(raw, &f) != nil || f == nil {
			return nil
		}
		if v, ok := jsnum.SafeInteger(*f); ok {
			return &v
		}
		return nil
	}
	kind := field(top, "event")
	n.EventID, n.DataType = field(top, "uuid"), field(top, "data_type")
	if n.EventID == nil && kind == nil {
		return n, false
	}
	n.Kind = "unrecognized"
	if kind != nil {
		n.Kind = *kind
	}
	data := object(top["data"])
	n.Malformed = data == nil
	_, names := data["order_uuid"]
	disputed := kind != nil && strings.HasPrefix(*kind, "dispute.") || n.DataType != nil && *n.DataType == "dispute" || names
	n.ReferenceID = field(data, "reference_id", "order_reference_id")
	if !disputed {
		n.OrderID = field(data, "order_uuid", "uuid", "sezzle_order_uuid")
		return n, true
	}
	// The uuid of a dispute's data is the dispute's, so only a field that says order counts.
	n.OrderID = field(data, "order_uuid", "sezzle_order_uuid")
	if n.DisputeID = field(data, "dispute_id"); n.DisputeID == nil {
		if v := number(data["dispute_id"]); v != nil {
			b, _ := json.Marshal(*v)
			n.DisputeID = gateway.Ptr(string(b))
		} else {
			n.DisputeID = field(data, "id")
		}
	}
	n.Dispute = &DisputeNotice{DisputeID: n.DisputeID, OrderID: n.OrderID, OrderReferenceID: field(data, "order_reference_id"), Type: field(data, "dispute_type"), Status: field(data, "dispute_status"),
		Amount: number(data["dispute_amount_in_cents"]), Currency: field(data, "dispute_currency"), DueDate: field(data, "dispute_due_date", "due_date")}
	return n, true
}
