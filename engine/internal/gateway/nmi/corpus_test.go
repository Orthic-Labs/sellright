package nmi

import (
	"encoding/json"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
)

type account struct {
	AccountID, StoreID string
	Method             gateway.Method
	Mode               gateway.Mode
	NMIEnvironment     gateway.Environment
	SecurityKey        string
}

func (a *account) account() *gateway.Account {
	if a == nil {
		return nil
	}
	return &gateway.Account{AccountID: a.AccountID, StoreID: a.StoreID, Method: a.Method, Mode: a.Mode,
		NMIEnvironment: a.NMIEnvironment, SecurityKey: gateway.Credential(a.SecurityKey)}
}

func testClient(t *testing.T, s *gatewaytest.Server) *Client {
	t.Helper()
	c, err := New(slog.New(slog.NewTextHandler(io.Discard, nil)), s.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	c.timeout = gatewaytest.Patience(nil)
	return c
}

var controlInTag = regexp.MustCompile(`<[^<>]*[\x01-\x08\x0b\x0c\x0e-\x1f][^<>]*>`)

// Every row was produced by the TypeScript client. The requests must match it byte for byte and every outcome,
// message and stored metadata text must be the same.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	rep := gatewaytest.NewReport(t)
	for _, r := range gatewaytest.Rows(t, "nmi.jsonl") {
		rep.Rows[r.Kind]++
		parse := func(v any) {
			if err := json.Unmarshal(r.In, v); err != nil {
				t.Fatalf("%v in %s", err, r.In)
			}
		}
		var got string
		srv.Script(r.Replies)
		c.timeout = gatewaytest.Patience(r.Replies)
		switch r.Kind {
		case "nmi.sale":
			var in struct {
				OrderCode, StoreID, AttemptID, Currency string
				Amount                                  int64
				Gateway                                 *account
				Token                                   json.RawMessage
				BillingAddress                          map[string]any
			}
			parse(&in)
			got = gatewaytest.JSON(t, gatewaytest.Flatten(c.CreatePayment(t.Context(), gateway.PaymentInput{OrderCode: in.OrderCode, StoreID: in.StoreID,
				AttemptID: in.AttemptID, Account: in.Gateway.account(), Amount: in.Amount, Currency: in.Currency, Token: in.Token, BillingAddress: in.BillingAddress})))
		case "nmi.refund":
			var in struct {
				StoreID, ProviderRef, Currency, IdempotencyKey string
				Amount                                         int64
				Gateway                                        *account
			}
			parse(&in)
			got = gatewaytest.JSON(t, gatewaytest.FlattenRefund(c.RefundPayment(t.Context(), gateway.RefundInput{Account: in.Gateway.account(),
				StoreID: in.StoreID, ProviderRef: in.ProviderRef, Amount: in.Amount, Currency: in.Currency, IdempotencyKey: in.IdempotencyKey})))
		case "nmi.query", "nmi.querymut":
			var in struct {
				Account                                          *account
				OrderReference, ProviderRef, Currency, Operation string
				Amount                                           int64
			}
			parse(&in)
			res, status := c.QueryPayment(t.Context(), Query{Account: in.Account.account(), OrderReference: in.OrderReference,
				ProviderRef: in.ProviderRef, Amount: in.Amount, Currency: in.Currency, Refund: in.Operation == "refund"})
			f := gatewaytest.Flatten(res)
			out := struct {
				gatewaytest.Flat
				Observed *string `json:"observed"`
			}{Flat: f}
			if status != "" {
				out.Observed = &status
			}
			got = gatewaytest.JSON(t, out)
		case "nmi.reference":
			var in []string
			parse(&in)
			got = gatewaytest.JSON(t, OrderReference(in[0], in[1]))
		case "nmi.testcard":
			var in []string
			parse(&in)
			got = gatewaytest.JSON(t, isTestCard(in[0], in[1]))
		case "sig.nmi":
			var in struct {
				Body, H, Secret string
				NowMs           int64
			}
			parse(&in)
			got = gatewaytest.JSON(t, VerifySignature(gatewaytest.Bytes(in.Body), in.H, gateway.Credential(in.Secret), time.UnixMilli(in.NowMs)))
		case "deadlines":
			var want []int64
			if json.Unmarshal(r.Out, &want) != nil || !slices.Contains(want, requestTimeout.Milliseconds()) {
				t.Errorf("the source's deadlines %s do not include %v", r.Out, requestTimeout)
			}
			continue
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
		if r.Error != nil || !gatewaytest.SameJSON(t, got, string(r.Out)) {
			if len(r.Replies) == 1 && controlInTag.MatchString(r.Replies[0].Body) && strings.Contains(got, "invalid_query_response") {
				rep.Rows["stricter"]++ // the source reads a control character inside a tag as a space; this parser refuses the response
				continue
			}
			rep.Mismatch(r, got)
		} else if d := gatewaytest.DiffRequests(r.Requests, srv.Seen(), nil); d != "" {
			rep.Mismatch(r, d)
		}
	}
	rep.Done("nmi.sale", "nmi.refund", "nmi.query", "nmi.querymut", "nmi.reference", "nmi.testcard", "sig.nmi", "deadlines")
}
