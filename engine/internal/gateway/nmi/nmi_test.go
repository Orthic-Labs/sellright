package nmi

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
)

func sale(mode gateway.Mode) gateway.PaymentInput {
	return gateway.PaymentInput{OrderCode: "SR-1", AttemptID: "a1b2c3d4-0000", Amount: 1234, Currency: "USD", Token: []byte(`"tok"`),
		Account: &gateway.Account{AccountID: "a", Method: gateway.NMI, Mode: mode, SecurityKey: "synthetic-key"}}
}

const approved = "response=1&transactionid=123"

// A shopper closing the tab cancels the request context. The sale already in flight must still be read to its end.
func TestCallerCancellationDoesNotAbandonASale(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	srv.Script([]gatewaytest.Reply{{Body: approved}})
	if r := c.CreatePayment(ctx, sale(gateway.Test)); r.State != gateway.Settled {
		t.Errorf("got %s", r.State)
	}
}

// The first call leaves a pooled connection; the provider then closes it in the middle of the next sale. The transport
// must not repeat that sale by itself, and its outcome is unknown.
func TestDroppedReusedConnectionIsOneRequestAndPending(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	for range 20 {
		srv.Script([]gatewaytest.Reply{{Body: approved}, {Fault: "drop"}, {Body: approved}})
		c.CreatePayment(t.Context(), sale(gateway.Test))
		r := c.CreatePayment(t.Context(), sale(gateway.Test))
		if r.State != gateway.Pending || !r.NeedsReconciliation() || len(srv.Seen()) != 2 {
			t.Fatalf("got %s after %d requests", r.State, len(srv.Seen()))
		}
	}
}

func TestLogsHoldNoSecretOrProviderText(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	var out bytes.Buffer
	c.log = slog.New(slog.NewJSONHandler(&out, nil))
	srv.Script([]gatewaytest.Reply{{Body: "response=3&responsetext=Authentication+Failed+for+synthetic-key"}})
	c.CreatePayment(t.Context(), sale(gateway.Test))
	srv.Script([]gatewaytest.Reply{{Body: approved + "&avsresponse=N"}, {Fault: "drop"}})
	c.CreatePayment(t.Context(), sale(gateway.Live))
	if s := out.String(); strings.Count(s, "\n") != 2 || !strings.Contains(s, "CONFIG FAULT") || !strings.Contains(s, "reversal unconfirmed") ||
		strings.Contains(s, "synthetic-key") || strings.Contains(s, "Failed for") || strings.Contains(s, `"tok"`) {
		t.Errorf("log: %s", s)
	}
}

func TestLiveAccountNeverUsesTheSandbox(t *testing.T) {
	srv := gatewaytest.NewServer(t)
	c := testClient(t, srv)
	in := sale(gateway.Live)
	in.Account.NMIEnvironment = gateway.Sandbox
	srv.Script([]gatewaytest.Reply{{Body: approved}})
	if r := c.CreatePayment(t.Context(), in); r.State == gateway.Settled || len(srv.Seen()) != 0 {
		t.Errorf("got %s after %d requests", r.State, len(srv.Seen()))
	}
	in.Account.NMIEnvironment = "https://elsewhere.example"
	if r := c.CreatePayment(t.Context(), in); r.State == gateway.Settled || len(srv.Seen()) != 0 {
		t.Errorf("got %s after %d requests", r.State, len(srv.Seen()))
	}
}
