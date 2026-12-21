package orderstate

import (
	"encoding/json"
	"testing"
)

func TestTransitions(t *testing.T) {
	allowed := map[[2]State]bool{{PendingPayment, Paid}: true, {PendingPayment, Cancelled}: true, {Paid, PartiallyRefunded}: true, {Paid, Refunded}: true,
		{Paid, Cancelled}: true, {PartiallyRefunded, Refunded}: true}
	for _, from := range States() {
		if got, err := Parse(string(from)); err != nil || got != from {
			t.Errorf("%s does not parse: %v", from, err)
		}
		for _, to := range States() {
			if ok, err := CanTransition(from, to); err != nil || ok != allowed[[2]State{from, to}] {
				t.Errorf("%s -> %s: %t, %v", from, to, ok, err)
			}
		}
		for _, pair := range [][2]State{{from, "Lost"}, {"Lost", from}} {
			if _, err := CanTransition(pair[0], pair[1]); err == nil {
				t.Errorf("%v: an unknown state was answered", pair)
			}
		}
	}
	if _, err := Parse("Lost"); err == nil {
		t.Error("an unknown state parses")
	}
}

func TestMarkers(t *testing.T) {
	for raw, want := range map[string]bool{`{"vendure":{"financialReconciliationV1":null}}`: true, `{"vendure":{"financialReconciliationV1":false}}`: true,
		`{"vendure":{}}`: false, `{"vendure":[1]}`: false, `{"vendure":null}`: false, `[]`: false, `null`: false, ``: false} {
		if ReconciliationRequired(json.RawMessage(raw)) != want {
			t.Errorf("reconciliation of %q, want %t", raw, want)
		}
	}
	for raw, want := range map[string]bool{`{"phase":"prepared"}`: true, `{"phase":"failed"}`: true, `{"phase":"activated"}`: false, `{"phase":1}`: false, `{}`: false, `null`: false, `["prepared"]`: false} {
		if PendingEditStage(json.RawMessage(raw)) != want {
			t.Errorf("stage of %q, want %t", raw, want)
		}
	}
	if !IsEditRefund(json.RawMessage(`{"source":"order_edit"}`)) || IsEditRefund(json.RawMessage(`{"source":1}`)) || IsEditRefund(nil) {
		t.Error("edit refund tag")
	}
	if got := EditRefundReason("  "); got != "[order-edit] order edit" {
		t.Errorf("reason %q", got)
	}
}
