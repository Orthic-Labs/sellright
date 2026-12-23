package sezzle

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/fulfilment/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
)

type account struct {
	AccountID, StoreID    string
	Method                gateway.Method
	Mode                  gateway.Mode
	PublicKey, PrivateKey string
}

func (a *account) account() *gateway.Account {
	if a == nil {
		return nil
	}
	return &gateway.Account{AccountID: a.AccountID, StoreID: a.StoreID, Method: a.Method, Mode: a.Mode, PublicKey: gateway.Credential(a.PublicKey), PrivateKey: gateway.Credential(a.PrivateKey)}
}

func testClient(t *testing.T, s *gatewaytest.Server) *Client {
	t.Helper()
	c, err := New(s.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	c.authTimeout, c.timeout = gatewaytest.Patience(nil), gatewaytest.Patience(nil)
	return c
}

type sessionRow struct {
	Order struct {
		Code, Currency                                               string
		ReceiptToken                                                 *string
		GrandTotal, Subtotal, DiscountTotal, ShippingTotal, TaxTotal int64
		Metadata, ShippingAddress, BillingAddress                    json.RawMessage
	}
	Lines []struct {
		VariantName, VariantSku string
		ProductName             *string
		Quantity, UnitPrice     int64
	}
	Adjustments              []Adjustment
	Account                  *account
	Amount                   int64
	AttemptID, StorefrontURL string
	Balance                  bool
	Customer                 *struct {
		Email               string
		FirstName, LastName *string
	}
}

func (r sessionRow) snapshot() Snapshot {
	o := r.Order
	s := Snapshot{Account: *r.Account.account(), AttemptID: r.AttemptID, Amount: r.Amount, Balance: r.Balance, Code: o.Code, Currency: o.Currency, Subtotal: o.Subtotal, DiscountTotal: o.DiscountTotal,
		ShippingTotal: o.ShippingTotal, TaxTotal: o.TaxTotal, GrandTotal: o.GrandTotal, ShippingAddress: o.ShippingAddress, BillingAddress: o.BillingAddress, StorefrontURL: r.StorefrontURL, Adjustments: r.Adjustments}
	if o.ReceiptToken != nil {
		s.ReceiptToken = *o.ReceiptToken
	}
	for _, l := range r.Lines {
		s.Lines = append(s.Lines, Line{mail.LineLabel(l.ProductName, l.VariantName), l.VariantSku, l.Quantity, l.UnitPrice})
	}
	var m struct{ Contact struct{ Email string } }
	_ = json.Unmarshal(o.Metadata, &m)
	s.Email = m.Contact.Email
	if c := r.Customer; c != nil {
		s.Named, s.FirstName, s.LastName = true, c.FirstName, c.LastName
		if s.Email == "" {
			s.Email = c.Email
		}
	}
	return s
}

// Every row was produced by the TypeScript client. The requests must match it byte for byte and every outcome, message
// and stored metadata text must be the same.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	rep := gatewaytest.NewReport(t)
	for _, r := range gatewaytest.Rows(t, "sezzle.jsonl") {
		rep.Rows[r.Kind]++
		parse := func(raw json.RawMessage, v any) {
			if err := json.Unmarshal(raw, v); err != nil {
				t.Fatalf("%v in %s", err, raw)
			}
		}
		var got string
		var failed error
		srv.Script(r.Replies)
		c.authTimeout, c.timeout = gatewaytest.Patience(r.Replies), gatewaytest.Patience(r.Replies)
		switch r.Kind {
		case "verify":
			var in struct {
				StoreID, OrderCode, AttemptID, Currency string
				Amount                                  int64
				Gateway                                 *account
				Token                                   json.RawMessage
			}
			parse(r.In, &in)
			p, status := c.Verify(t.Context(), gateway.PaymentInput{OrderCode: in.OrderCode, StoreID: in.StoreID, AttemptID: in.AttemptID, Account: in.Gateway.account(), Amount: in.Amount, Currency: in.Currency, Token: in.Token})
			f := gatewaytest.Flatten(p)
			if status != "" {
				f.Observed = &status
			}
			got = gatewaytest.JSON(t, f)
		case "refund":
			var in struct {
				StoreID, ProviderRef, Currency, IdempotencyKey string
				Amount                                         int64
				Gateway                                        *account
			}
			parse(r.In, &in)
			got = gatewaytest.JSON(t, gatewaytest.FlattenRefund(c.RefundPayment(t.Context(), gateway.RefundInput{Account: in.Gateway.account(), StoreID: in.StoreID, ProviderRef: in.ProviderRef, Amount: in.Amount,
				Currency: in.Currency, IdempotencyKey: in.IdempotencyKey})))
		case "captureOrder", "releaseOrder":
			var in struct {
				Gateway                  *account
				Ref, Currency, RequestID string
				Amount                   int64
			}
			parse(r.In, &in)
			do := c.CaptureOrder
			if r.Kind == "releaseOrder" {
				do = c.ReleaseOrder
			}
			failed, got = do(t.Context(), *in.Gateway.account(), in.Ref, Money{in.Amount, in.Currency}, in.RequestID), "true"
		case "session":
			var in sessionRow
			parse(r.In, &in)
			var out struct {
				ProviderRef string `json:"providerRef"`
				CheckoutURL string `json:"checkoutUrl"`
			}
			p, err := Prepare(in.snapshot())
			if failed = err; err == nil {
				var s Session
				s, failed = c.CreateSession(t.Context(), p)
				out.ProviderRef, out.CheckoutURL = s.ProviderRef, s.CheckoutURL
			}
			got = gatewaytest.JSON(t, out)
		case "notice":
			var body string
			parse(r.In, &body)
			n, ok := ParseNotice(gatewaytest.Bytes(body))
			if got = "null"; ok {
				got = gatewaytest.JSON(t, flatNotice(n))
			}
		case "signature":
			var in struct {
				Body, Key string
				H         *string
			}
			parse(r.In, &in)
			h := ""
			if in.H != nil {
				h = *in.H
			}
			got = gatewaytest.JSON(t, VerifySignature(gatewaytest.Bytes(in.Body), h, gateway.Credential(in.Key)))
		case "decision":
			var in struct {
				Order                  string
				Payable                bool
				Cancelled              *string
				AgeMs, SessionExpiryMs int64
			}
			parse(r.In, &in)
			got = decide(in.Order, in.Payable, in.Cancelled, in.AgeMs, in.SessionExpiryMs)
		default:
			t.Fatalf("unknown row %s", r.Kind)
		}
		if failed != nil {
			text := failed.Error()
			if errors.Is(failed, ErrUnreadable) {
				text = "unreadable"
			}
			if r.Error == nil || *r.Error != text {
				rep.Mismatch(r, "error "+text)
				continue
			}
		} else if r.Error != nil || !gatewaytest.SameJSON(t, got, string(r.Out)) {
			rep.Mismatch(r, got)
			continue
		}
		if seen := srv.Seen(); len(seen) != len(r.Requests) || !slices.EqualFunc(seen, r.Requests, same) {
			rep.Mismatch(r, "requests "+gatewaytest.JSON(t, seen)+"\n wanted "+gatewaytest.JSON(t, r.Requests))
		}
	}
	rep.Done("verify", "refund", "captureOrder", "releaseOrder", "session", "notice", "signature", "decision")
}

// same compares what Sezzle receives. Connection handling differs between two HTTP libraries.
func same(got, want gatewaytest.Request) bool {
	for _, h := range []string{"accept-encoding", "connection", "host"} {
		delete(got.Headers, h)
		delete(want.Headers, h)
	}
	if len(got.Headers) != len(want.Headers) {
		return false
	}
	for k, v := range want.Headers {
		if got.Headers[k] != v {
			return false
		}
	}
	return got.Method == want.Method && got.URL == want.URL && got.Body == want.Body
}

func flatNotice(n Notice) any {
	details := map[string]any{"receivedAt": "2026-09-21T14:13:20.000Z", "dataType": n.DataType, "orderUuid": n.OrderID, "referenceId": n.ReferenceID}
	if n.Malformed {
		details["malformed"] = true
	}
	if n.Dispute != nil {
		details["dispute"] = n.Dispute
	}
	return map[string]any{"eventId": n.EventID, "eventType": n.Kind, "providerRef": n.Subject(), "orderUuid": n.OrderID, "disputeId": n.DisputeID, "details": details}
}

func decide(raw string, payable bool, cancelled *string, age, expiry int64) string {
	var o *Order
	if json.Unmarshal([]byte(raw), &o) != nil {
		return `{"status":"unreadable","decision":null}`
	}
	want := Money{1234, "USD"}
	reason := ""
	if cancelled != nil {
		reason = *cancelled
	}
	d := o.Decide(Facts{Reference: "a1b2c3d4-0000-4000-8000-00000000000f", Amount: want, Payable: payable, Cancelled: reason, Age: time.Duration(age) * time.Millisecond, Expiry: time.Duration(expiry) * time.Millisecond, Now: time.Now()})
	out := map[string]string{"kind": map[Step]string{Wait: "wait", Capture: "capture", Release: "release", Released: "released", Expire: "expire"}[d.Step]}
	if d.Reason != "" {
		out["reason"] = d.Reason
	}
	b, _ := json.Marshal(map[string]any{"status": o.Status(want, time.Now()), "decision": out})
	return string(b)
}
