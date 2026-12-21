package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

func TestOutcomesAreClosed(t *testing.T) {
	for s, want := range map[gateway.State]gateway.Outcome{gateway.Settled: gateway.Approved, gateway.Authorized: gateway.Approved,
		gateway.Declined: gateway.NotCharged, gateway.Failed: gateway.NotCharged, gateway.Pending: gateway.Unknown} {
		if got, err := s.Outcome(); got != want || err != nil {
			t.Errorf("%s: %v %v", s, got, err)
		}
	}
	for _, s := range []gateway.State{"", "settled", "Refunded"} {
		if got, err := s.Outcome(); got != gateway.Unknown || err == nil {
			t.Errorf("%q: %v %v, want unknown and an error", s, got, err)
		}
	}
}

func TestOnlyTestEnvironmentMayUseAnotherHost(t *testing.T) {
	good := "http://127.0.0.1:47101"
	for _, e := range []gateway.TestEndpoint{{Env: "production", BaseURL: good}, {Env: "development", BaseURL: good}, {BaseURL: good},
		{Env: "test", BaseURL: "https://secure.nmi.com.evil.example"}, {Env: "test", BaseURL: "http://localhost:1"}, {Env: "test", BaseURL: "http://10.0.0.1"},
		{Env: "test", BaseURL: "http://u:p@127.0.0.1:1"}, {Env: "test", BaseURL: "http://127.0.0.1:1?x=1"}, {Env: "test", BaseURL: "127.0.0.1:1"}} {
		if _, err := e.Origins("secure.nmi.com"); !errors.Is(err, gateway.ErrTestEndpoint) {
			t.Errorf("%+v was accepted: %v", e, err)
		}
	}
	origin, err := gateway.TestEndpoint{Env: "production"}.Origins("secure.nmi.com")
	if err != nil || origin("secure.nmi.com") != "https://secure.nmi.com" || origin("other.example") != "" {
		t.Errorf("production origins: %v", err)
	}
	if origin, err = (gateway.TestEndpoint{Env: "test", BaseURL: good}).Origins("secure.nmi.com"); err != nil || origin("secure.nmi.com") != good+"/secure.nmi.com" {
		t.Errorf("test origin: %v", err)
	}
}

type fake struct{ gateway.Provider }

func (fake) Method() gateway.Method { return gateway.NMI }

func TestRegistry(t *testing.T) {
	r, err := gateway.NewRegistry(fake{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"manual", "cod", "gift_card"} {
		p, err := r.Get(m)
		if err != nil {
			t.Fatal(err)
		}
		pay := p.CreatePayment(context.Background(), gateway.PaymentInput{Amount: 500, Currency: "USD"})
		if pay.State != gateway.Failed || *pay.ErrorMessage != m+" is an internal/offline tender and cannot be settled from shopper checkout" {
			t.Errorf("%s settled a shopper payment: %+v", m, pay)
		}
		if ref := p.RefundPayment(context.Background(), gateway.RefundInput{}); ref.State != gateway.Settled || ref.ProviderRef != nil {
			t.Errorf("%s refund: %+v", m, ref)
		}
	}
	if p, err := r.Get("paypal"); p != nil || err != nil {
		t.Errorf("an unknown method: %v %v", p, err)
	}
	if p, err := r.Get("sezzle"); p != nil || err == nil {
		t.Error("a supported method with no provider must be an error")
	}
	if _, err := gateway.NewRegistry(fake{}, fake{}); err == nil {
		t.Error("a method was registered twice")
	}
}

func TestAccountsDoNotPrintSecrets(t *testing.T) {
	a := gateway.Account{AccountID: "a", Method: gateway.NMI, Mode: gateway.Test, SecurityKey: "visible"}
	b, _ := json.Marshal(a)
	if s := string(b) + string(a.Identity()); json.Valid(b) && strings.Contains(s, "visible") {
		t.Errorf("a key was printed: %s", s)
	}
	if _, err := gateway.NewAccounts(nil, secrets.Key{}, `[{"securityKey":"visible"}]`).Configured("s", gateway.NMI, "a", ""); err == nil || strings.Contains(err.Error(), "visible") {
		t.Errorf("got %v", err)
	}
}
