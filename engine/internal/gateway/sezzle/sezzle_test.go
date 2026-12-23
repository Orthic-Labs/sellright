package sezzle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
)

const signedIn = `{"token":"synthetic-token"}`

func testAccount(mode gateway.Mode) gateway.Account {
	return gateway.Account{AccountID: "a", Method: gateway.Sezzle, Mode: mode, PublicKey: "synthetic-public", PrivateKey: "synthetic-private"}
}

// A cancelled caller, be it a shopper who left or a worker told to stop, must not turn a capture in flight into an
// unknown one.
func TestCallerCancellationDoesNotAbandonACapture(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	srv.Script([]gatewaytest.Reply{{Body: signedIn}, {Body: `{"uuid":"c"}`}})
	if err := c.CaptureOrder(ctx, testAccount(gateway.Test), "o", Money{1, "USD"}, "x:capture"); err != nil {
		t.Error(err)
	}
}

// The transport must not send a money request again by itself when a kept connection dies under it.
func TestDroppedConnectionIsOneRequest(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	for range 20 {
		for name, do := range map[string]func() error{
			"capture": func() error {
				return c.CaptureOrder(t.Context(), testAccount(gateway.Test), "o", Money{1, "USD"}, "x:capture")
			},
			"release": func() error {
				return c.ReleaseOrder(t.Context(), testAccount(gateway.Test), "o", Money{1, "USD"}, "x:release")
			},
		} {
			srv.Script([]gatewaytest.Reply{{Body: signedIn}, {Fault: "drop"}, {Body: `{"uuid":"c"}`}})
			if err := do(); err == nil || len(srv.Seen()) != 2 {
				t.Fatalf("%s: %v after %d requests", name, err, len(srv.Seen()))
			}
		}
		acc := testAccount(gateway.Test)
		srv.Script([]gatewaytest.Reply{{Body: signedIn}, {Fault: "drop"}, {Body: `{"uuid":"c"}`}})
		if r := c.RefundPayment(t.Context(), gateway.RefundInput{Account: &acc, ProviderRef: "o", Amount: 1, Currency: "USD", IdempotencyKey: "k"}); r.State != gateway.Pending || len(srv.Seen()) != 2 {
			t.Fatalf("refund: %s after %d requests", r.State, len(srv.Seen()))
		}
	}
}

// Error texts are stored on attempts and events, where staff read them.
func TestErrorsHoldNoSecretOrProviderText(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	secret := `{"message":"synthetic-private synthetic-token card 4111"}`
	for _, replies := range [][]gatewaytest.Reply{
		{{Status: 401, Body: secret}}, {{Body: secret}}, {{Body: signedIn}, {Status: 422, Body: secret}}, {{Body: signedIn}, {Body: "x" + secret}}, {{Body: signedIn}, {Fault: "drop"}}, {{Fault: "stall"}}, {{Body: signedIn}, {Fault: "partial", Body: secret}},
	} {
		srv.Script(replies)
		c.authTimeout, c.timeout = gatewaytest.Patience(replies), gatewaytest.Patience(replies)
		_, err := c.GetOrder(t.Context(), testAccount(gateway.Live), "o")
		if err == nil {
			t.Fatalf("%v was accepted", replies)
		}
		for _, word := range []string{"synthetic", "4111", "127.0.0.1", "http"} {
			if strings.Contains(strings.ToLower(err.Error()), word) && err.Error() != "fetch failed" {
				t.Errorf("%q names %q", err, word)
			}
		}
	}
}

func TestOnlyTheSandboxHostSeesATestAccount(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	for mode, host := range map[gateway.Mode]string{gateway.Test: "/sandbox.gateway.sezzle.com/", gateway.Live: "/gateway.sezzle.com/"} {
		srv.Script([]gatewaytest.Reply{{Body: signedIn}, {Body: "{}"}})
		if _, err := c.GetOrder(t.Context(), testAccount(mode), "o"); err != nil {
			t.Fatal(err)
		}
		for _, r := range srv.Seen() {
			if !strings.HasPrefix(r.URL, host) {
				t.Errorf("%s account used %s", mode, r.URL)
			}
		}
	}
	if _, err := New(gateway.TestEndpoint{Env: "production", BaseURL: "http://127.0.0.1:1"}); err == nil {
		t.Error("a production engine took a test endpoint")
	}
}

func TestFindRefund(t *testing.T) {
	var o Order
	if err := json.Unmarshal([]byte(`{"authorization":{"refunds":[null,{"uuid":"a","amount":{"amount_in_cents":500,"currency":"USD"}},{"uuid":"b","amount":{"amount_in_cents":700,"currency":"USD"}},
		{"uuid":"c","amount":{"amount_in_cents":700,"currency":"USD"}},{"uuid":"","amount":{"amount_in_cents":900,"currency":"USD"}},{"uuid":"d","amount":{"amount_in_cents":800,"currency":"EUR"}}]}}`), &o); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cents       int64
		bound, want string
		claimed     map[string]bool
		err         error
	}{{500, "", "a", nil, nil}, {500, "a", "a", nil, nil}, {600, "a", "", nil, ErrRefundAmount}, {500, "x", "", nil, nil}, {700, "", "", nil, ErrAmbiguousRefund}, {700, "", "c", map[string]bool{"b": true}, nil},
		{500, "", "", map[string]bool{"a": true}, nil}, {900, "", "", nil, nil}, {800, "", "", nil, nil}} {
		r, err := o.FindRefund(Money{c.cents, "USD"}, c.bound, c.claimed)
		got := ""
		if r.State == gateway.Settled {
			got = *r.ProviderRef
		}
		if got != c.want || err != c.err {
			t.Errorf("%+v: %q, %v", c, got, err)
		}
	}
}
