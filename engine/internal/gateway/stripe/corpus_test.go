package stripe

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

func syntheticEnv() EnvCreds {
	return EnvCreds{Test: Creds{"sk_test_synthetic", "whsec_synthetic", "pk_test_synthetic"},
		Live: Creds{"sk_live_synthetic", "whsec_synthetic2", "pk_live_synthetic"}}
}

func testService(t *testing.T, s *gatewaytest.Server) *Service {
	t.Helper()
	svc, err := New(nil, secrets.Key{}, syntheticEnv(), s.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	svc.client.timeout = gatewaytest.Patience(nil)
	svc.client.sleep = func(d time.Duration) {
		if d != 500*time.Millisecond {
			t.Errorf("retry delay %v", d)
		}
	}
	return svc
}

var (
	generatedKey = regexp.MustCompile(`^stripe-node-retry-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	timeoutText  = regexp.MustCompile(`\(\d+ms\)`) // the corpus and this test use short deadlines
)

const testStore = "11111111-1111-4111-8111-111111111111"

func slim(pi Intent) map[string]any {
	opt := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	return map[string]any{"id": opt(pi.ID), "amount": pi.Amount, "currency": opt(pi.Currency), "status": pi.Status, "orderCode": opt(pi.Metadata["orderCode"])}
}

// named puts back the reference that this engine leaves out of a payment made for another order (#250).
func named(f *gatewaytest.Flat, pi Intent, order string, rep *gatewaytest.Report) {
	if code, ok := pi.Metadata["orderCode"]; (!ok || code != order) && f.State == gateway.Failed && f.ProviderRef == nil && pi.ID != "" {
		f.ProviderRef = &pi.ID
		rep.Rows["another order's"]++
	}
}

// Every row was produced by the TypeScript client and the official SDK. Requests, retries, outcomes, messages and
// stored metadata text must match. User-Agent is the one intended difference: it names the client library.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	s := testService(t, srv)
	rep := gatewaytest.NewReport(t)
	for _, r := range gatewaytest.Rows(t, "stripe.jsonl") {
		rep.Rows[r.Kind]++
		var in struct {
			OrderCode, StoreID, Currency, ID     string
			ProviderRef, IdempotencyKey          string
			StripeMode, Mode                     gateway.Mode
			Amount                               int64
			Token, PI                            json.RawMessage
			PriceID, SuccessURL, CancelURL       string
			CustomerEmail, CustomerID, ReturnURL string
			Metadata                             map[string]string
			Body, H, Secret                      string
			NowMs                                int64
		}
		if r.Kind != "deadlines" {
			if err := json.Unmarshal(r.In, &in); err != nil {
				t.Fatalf("%v in %s", err, r.In)
			}
		}
		srv.Script(r.Replies)
		s.client.timeout = gatewaytest.Patience(r.Replies)
		ctx := t.Context()
		var got any
		var err error
		switch r.Kind {
		case "stripe.pay":
			f := gatewaytest.Flatten(s.CreatePayment(ctx, gateway.PaymentInput{OrderCode: in.OrderCode, StoreID: in.StoreID, Amount: in.Amount,
				Currency: in.Currency, Token: in.Token, StripeMode: in.StripeMode}))
			if len(r.Replies) > 0 {
				if pi, err := ParseIntent([]byte(r.Replies[len(r.Replies)-1].Body)); err == nil {
					named(&f, pi, in.OrderCode, rep)
				}
			}
			got = f
		case "stripe.refund":
			got = gatewaytest.FlattenRefund(s.RefundPayment(ctx, gateway.RefundInput{StoreID: in.StoreID, ProviderRef: in.ProviderRef, Amount: in.Amount,
				Currency: in.Currency, StripeMode: in.StripeMode, IdempotencyKey: in.IdempotencyKey}))
		case "stripe.retrieve":
			var pi Intent
			pi, err = s.RetrieveIntent(ctx, testStore, gateway.Test, in.ID)
			m := slim(pi)
			m["lastError"] = pi.LastPaymentError
			got = m
		case "stripe.cancel":
			var pi Intent
			pi, err = s.CancelIntent(ctx, testStore, gateway.Test, in.ID)
			got = slim(pi)
		case "stripe.search":
			var pis []Intent
			pis, err = s.SearchIntents(ctx, testStore, gateway.Test, in.OrderCode)
			rows := []any{}
			for _, pi := range pis {
				rows = append(rows, slim(pi))
			}
			got = rows
		case "stripe.refunds":
			var refunds []Refund
			refunds, _, err = s.ListRefunds(ctx, testStore, gateway.Test, in.ID)
			rows := []any{}
			for _, x := range refunds {
				rows = append(rows, map[string]any{"id": x.ID, "amount": x.Amount, "status": x.Status, "metadata": x.Metadata, "pi": x.PaymentIntentID})
			}
			got = rows
		case "stripe.create":
			var secret, id string
			secret, id, err = s.CreateIntent(ctx, NewIntent{in.OrderCode, in.StoreID, in.Amount, in.Currency, in.Mode, in.IdempotencyKey})
			got = map[string]string{"clientSecret": secret, "intentId": id}
		case "stripe.checkout":
			var url, id string
			url, id, err = s.CreateSubscriptionCheckout(ctx, gateway.Test, SubscriptionCheckout{PriceID: in.PriceID, SuccessURL: in.SuccessURL,
				CancelURL: in.CancelURL, CustomerEmail: in.CustomerEmail, StoreID: in.Metadata["storeId"], OrderCode: in.Metadata["orderCode"],
				CustomerID: in.Metadata["customerId"], IdempotencyKey: in.IdempotencyKey})
			got = map[string]string{"url": url, "sessionId": id}
		case "stripe.portal":
			got, err = s.CreateBillingPortal(ctx, testStore, gateway.Test, in.CustomerID, in.ReturnURL)
		case "stripe.verify":
			pi, perr := ParseIntent(in.PI)
			if perr != nil {
				t.Fatal(perr)
			}
			f := gatewaytest.Flatten(VerifyIntent(pi, in.OrderCode, in.Amount, in.Currency, in.StripeMode))
			named(&f, pi, in.OrderCode, rep)
			got = f
		case "sig.stripe":
			now := time.UnixMilli(in.NowMs)
			if shape := PrecheckSignature(in.H, now); string(shape) != r.Shape {
				rep.Mismatch(r, "shape "+string(shape)+", want "+r.Shape)
				continue
			}
			e, verr := VerifyWebhook(gatewaytest.Bytes(in.Body), in.H, gateway.Credential(in.Secret), now)
			got = verr == nil
			if verr == nil && r.Event != nil && (e.ID != deref(r.Event[0]) || e.Type != deref(r.Event[1])) {
				rep.Mismatch(r, "event "+e.ID+" "+e.Type)
				continue
			}
		case "deadlines":
			var want []int64
			if json.Unmarshal(r.Out, &want) != nil || !slices.Contains(want, RequestTimeout.Milliseconds()) {
				t.Errorf("the source's deadlines %s do not include %v", r.Out, RequestTimeout)
			}
			continue
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
		text := func(s string) string { return timeoutText.ReplaceAllString(s, "(Nms)") }
		normalize := func(s string) string {
			if generatedKey.MatchString(s) {
				return "generated"
			}
			return s
		}
		switch {
		case r.Error != nil && (err == nil || text(err.Error()) != text(*r.Error)):
			rep.Mismatch(r, gatewaytest.JSON(t, got)+" error "+errText(err))
		case r.Error == nil && (err != nil || !gatewaytest.SameJSON(t, text(gatewaytest.JSON(t, got)), text(string(r.Out)))):
			if f, ok := got.(gatewaytest.Flat); ok && r.Kind == "stripe.refund" && f.State == gateway.Pending && errorStatusWithoutError(r) {
				rep.Rows["stricter"]++ // both are Pending; the source takes {} from a 400 or 500 for a refund, so it gives no message
				continue
			}
			rep.Mismatch(r, gatewaytest.JSON(t, got)+" error "+errText(err))
		default:
			if d := gatewaytest.DiffRequests(r.Requests, srv.Seen(), normalize, "user-agent"); d != "" {
				rep.Mismatch(r, d)
			}
			if len(srv.Seen()) == 2 && srv.Seen()[0].Method == "POST" && srv.Seen()[1].Method == "POST" &&
				srv.Seen()[0].Headers["idempotency-key"] != srv.Seen()[1].Headers["idempotency-key"] {
				rep.Mismatch(r, "the retry changed the idempotency key")
			}
		}
	}
	rep.Done("another order's", "stripe.pay", "stripe.refund", "stripe.retrieve", "stripe.cancel", "stripe.search", "stripe.refunds", "stripe.create",
		"stripe.checkout", "stripe.portal", "stripe.verify", "sig.stripe", "deadlines")
}

func errorStatusWithoutError(r gatewaytest.Row) bool {
	if len(r.Requests) == 0 || len(r.Requests) > len(r.Replies) {
		return false
	}
	last := r.Replies[len(r.Requests)-1]
	return last.Status >= 400 && last.Body == "{}"
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func errText(err error) string {
	if err == nil {
		return "none"
	}
	return err.Error()
}
