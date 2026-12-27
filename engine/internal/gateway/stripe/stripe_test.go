package stripe

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func payment() gateway.PaymentInput {
	return gateway.PaymentInput{OrderCode: "SR-1", StoreID: testStore, Amount: 1234, Currency: "USD", Token: []byte(`"pi_1"`), StripeMode: gateway.Test}
}

func refund() gateway.RefundInput {
	return gateway.RefundInput{StoreID: testStore, ProviderRef: "pi_1", Amount: 500, Currency: "USD", StripeMode: gateway.Test, IdempotencyKey: "k"}
}

// Answers on which the TypeScript client throws or never returns (scripts/oracle/gateway-faults.vec.ts). Here each has
// an outcome: a payment and a refund stay Pending, and a list never reads as empty.
func TestAnswersTheSourceDoesNotSurvive(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	s := testService(t, srv)
	for _, body := range []string{`"maintenance"`, `5`, `true`, `null`, `[]`, `{"error":true}`, `{"error":7}`, `{"id":"pi_1","amount":1234}`,
		`{"id":"pi_1","amount":1234.5,"currency":"usd","status":"processing"}`, `{"data":null}`, `{"data":[null]}`} {
		reply := []gatewaytest.Reply{{Body: body}}
		srv.Script(reply)
		if r := s.CreatePayment(t.Context(), payment()); r.State != gateway.Pending || r.ErrorMessage == nil {
			t.Errorf("payment on %s: %+v", body, r)
		}
		srv.Script(reply)
		if r := s.RefundPayment(t.Context(), refund()); r.State != gateway.Pending {
			t.Errorf("refund on %s: %s", body, r.State)
		}
		srv.Script(reply)
		if _, err := s.SearchIntents(t.Context(), testStore, gateway.Test, "SR-1"); err == nil {
			t.Errorf("search on %s found nothing instead of failing", body)
		}
		srv.Script(reply)
		if _, _, err := s.ListRefunds(t.Context(), testStore, gateway.Test, "pi_1"); err == nil {
			t.Errorf("refund list on %s is empty instead of an error", body)
		}
	}
	srv.Script([]gatewaytest.Reply{{Body: `{"object":"payment_intent"}`}})
	if _, _, err := s.CreateIntent(t.Context(), NewIntent{OrderCode: "SR-1", StoreID: testStore, Amount: 1, Currency: "USD", Mode: gateway.Test}); err == nil {
		t.Error("minted an intent with no id")
	}
}

// A read that fails says nothing about the charge. Only Stripe's "no such intent" and a store with no key are Failed.
func TestFailedRetrievalIsPending(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	s := testService(t, srv)
	e := func(status int, body string) gatewaytest.Reply { return gatewaytest.Reply{Status: status, Body: body} }
	twice := func(r gatewaytest.Reply) []gatewaytest.Reply { return []gatewaytest.Reply{r, r} }
	for name, c := range map[string]struct {
		replies []gatewaytest.Reply
		want    gateway.State
	}{
		"timeout":        {twice(gatewaytest.Reply{Fault: "stall"}), gateway.Pending},
		"drop":           {twice(gatewaytest.Reply{Fault: "drop"}), gateway.Pending},
		"cut body":       {twice(gatewaytest.Reply{Fault: "partial", Body: `{"id":`}), gateway.Pending},
		"5xx":            {twice(e(500, `{"error":{"message":"x"}}`)), gateway.Pending},
		"5xx empty":      {twice(e(500, `{}`)), gateway.Pending},
		"rate limit":     {twice(e(429, `{"error":{"type":"invalid_request_error"}}`)), gateway.Pending},
		"400 rate limit": {twice(e(400, `{"error":{"code":"rate_limit"}}`)), gateway.Pending},
		"bad key":        {twice(e(401, `{"error":{"type":"invalid_request_error"}}`)), gateway.Pending},
		"primitive":      {twice(e(200, `"maintenance"`)), gateway.Pending},
		"html":           {twice(e(200, `<html>`)), gateway.Pending},
		"no such intent": {twice(e(404, `{"error":{"type":"invalid_request_error","message":"No such payment_intent"}}`)), gateway.Failed},
		"another order":  {twice(e(200, `{"id":"pi_1","amount":1234,"currency":"usd","status":"succeeded","metadata":{"orderCode":"SR-2"}}`)), gateway.Failed},
	} {
		srv.Script(c.replies)
		s.client.timeout = gatewaytest.Patience(c.replies)
		r := s.CreatePayment(t.Context(), payment())
		if foreign := name == "another order"; r.State != c.want || foreign != (r.ProviderRef == nil) || !foreign && *r.ProviderRef != "pi_1" {
			t.Errorf("%s: %+v", name, r)
		}
		if c.want == gateway.Pending && (string(r.Metadata) != `{"gateway":{"mode":"test"}}` || *r.ErrorMessage != "Stripe payment outcome requires reconciliation") {
			t.Errorf("%s: %s %s", name, r.Metadata, *r.ErrorMessage)
		}
	}
}

type storeDB struct{ err error }

func (d storeDB) WithStore(context.Context, string, func(context.Context, *tenancy.Tx) error) error {
	return d.err
}

func TestMissingKeyIsNotAnOutage(t *testing.T) {
	down := errors.New("password=visible connection refused")
	for _, c := range []struct {
		db            storeDB
		want          gateway.State
		notConfigured bool
	}{{storeDB{}, gateway.Failed, true}, {storeDB{down}, gateway.Pending, false}} {
		s, err := New(c.db, secrets.Key{}, EnvCreds{}, gateway.TestEndpoint{})
		if err != nil {
			t.Fatal(err)
		}
		r := s.CreatePayment(t.Context(), payment())
		if r.State != c.want || strings.Contains(*r.ErrorMessage, "visible") {
			t.Errorf("payment: %s %s", r.State, *r.ErrorMessage)
		}
		if _, err := s.RetrieveIntent(t.Context(), testStore, gateway.Test, "pi_1"); gateway.NotConfigured(err) != c.notConfigured {
			t.Errorf("not configured %t: %v", !c.notConfigured, err)
		}
		if r := s.RefundPayment(t.Context(), refund()); r.State != gateway.Pending {
			t.Errorf("refund: %s", r.State)
		}
	}
}

func TestOversizedResponseIsNotATruncatedOne(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	s := testService(t, srv)
	srv.Script([]gatewaytest.Reply{{Body: `{"id":"re_1","status":"succeeded"}`, Pad: []any{" ", float64(maxResponseBytes)}}})
	if r := s.RefundPayment(t.Context(), refund()); r.State != gateway.Pending {
		t.Errorf("got %s", r.State)
	}
}

// A refund on a pooled connection that dies is retried once by this client, with the same key, and not also by net/http.
func TestAttemptsAreBounded(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	s := testService(t, srv)
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // and a caller that has gone away does not abandon it
	for range 20 {
		srv.Script([]gatewaytest.Reply{{Body: `{"id":"re_0","status":"succeeded"}`}, {Fault: "drop"}, {Fault: "drop"}, {Body: `{"id":"re_1","status":"succeeded"}`}})
		s.RefundPayment(ctx, refund())
		r := s.RefundPayment(ctx, refund())
		seen := srv.Seen()
		if r.State != gateway.Pending || len(seen) != 3 || seen[1].Headers["idempotency-key"] != "k" || seen[2].Headers["idempotency-key"] != "k" {
			t.Fatalf("got %s after %d requests", r.State, len(seen))
		}
	}
}

func (storeDB) WithoutStore(context.Context, func(context.Context, *tenancy.Tx) error) error {
	return errors.New("this fake has no database")
}
