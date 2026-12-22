package settletest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func metadata(ctx context.Context, tx *tenancy.Tx, orderID string) (raw json.RawMessage) {
	_ = tx.QueryRow(ctx, `SELECT metadata FROM "order" WHERE id = $1`, orderID).Scan(&raw)
	return raw
}

func note(ctx context.Context, tx *tenancy.Tx, orderID, action string, data map[string]any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, 'test-policy', 'order', $2, $3, $4::text::jsonb)", tx.StoreID(), orderID, action, string(b))
	return err
}

func holdNames(rows []reservation.Row) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.Kind+":"+r.OwnerKey+":"+string(r.State))
	}
	slices.Sort(out)
	return out
}

// Scripted is the policy settlement-lib.ts registers under the same id: order metadata tells each hook what to do.
func Scripted(id string) policy.Policy {
	script := func(raw json.RawMessage, hook string) string {
		var m struct{ Hooks map[string]map[string]string }
		_ = json.Unmarshal(raw, &m)
		return m.Hooks[id][hook]
	}
	act := func(ctx context.Context, tx *tenancy.Tx, orderID, hook, how string) error {
		switch how {
		case "throw":
			if err := note(ctx, tx, orderID, "lost", map[string]any{"id": id, "hook": hook}); err != nil {
				return err
			}
			if id == "alpha" { // a crash must be contained like an error
				panic("hook failed")
			}
			return errors.New("hook failed")
		case "sql":
			_, err := tx.Exec(ctx, "SELECT 1/0")
			return err
		}
		return nil
	}
	held := func(owner string) []policy.ReservationRequest {
		return []policy.ReservationRequest{{Kind: "credit", OwnerKey: owner}}
	}
	p := policy.Policy{ID: id}
	if id == "alpha" {
		p.ParseExtension = func(raw json.RawMessage) (json.RawMessage, bool) {
			if raw == nil {
				return nil, true
			}
			var v struct{ Source *string }
			if json.Unmarshal(raw, &v) != nil || v.Source == nil {
				return nil, false
			}
			b, err := json.Marshal(map[string]string{"source": *v.Source})
			return b, err == nil
		}
	}
	p.BeforePaymentAttempt = func(ctx context.Context, tx *tenancy.Tx, in policy.AttemptInput) (policy.AttemptDecision, error) {
		if err := in.Held.Check(tx); err != nil {
			return policy.AttemptDecision{}, err
		}
		how := script(in.Order.Metadata, "attempt")
		if err := act(ctx, tx, in.Order.ID, "attempt", how); err != nil {
			return policy.AttemptDecision{}, err
		}
		if how == "veto" {
			state := "Held"
			return policy.AttemptDecision{Veto: &policy.Veto{Code: "VETO_" + id, Message: "vetoed by " + id, State: &state}}, nil
		}
		d := policy.AttemptDecision{Allow: true}
		switch how {
		case "reserve":
			d.Reserve = held(id)
			d.Reserve[0].Holder, d.Reserve[0].ReleaseOnFullRefund = json.RawMessage(`{"by":"`+id+`"}`), true
		case "reserve_same":
			d.Reserve = held("same")
		}
		return d, note(ctx, tx, in.Order.ID, "attempt_seen", map[string]any{"id": id, "provider": in.Provider, "purpose": in.Purpose, "holds": holdNames(in.Reservations)})
	}
	p.BeforeCapture = func(ctx context.Context, tx *tenancy.Tx, in policy.CaptureInput) (policy.CaptureDecision, error) {
		how := script(in.Order.Metadata, "capture")
		if how == "cancel" {
			return policy.CaptureDecision{Action: policy.CancelCapture, Reason: "because_" + id}, nil
		}
		return policy.CaptureDecision{Action: policy.Capture}, act(ctx, tx, in.Order.ID, "capture", how)
	}
	p.AuthorizeInvoiceEffect = func(ctx context.Context, tx *tenancy.Tx, in policy.InvoiceEffectInput) (policy.InvoiceDecision, error) {
		if in.Order == nil {
			return policy.InvoiceDecision{Action: policy.ApplyEffect}, nil
		}
		how := script(in.Order.Metadata, "invoice")
		if err := act(ctx, tx, in.Order.ID, "invoice", how); err != nil {
			return policy.InvoiceDecision{}, err
		}
		var licence any
		if in.License != nil {
			licence = in.License.Status
		}
		if err := note(ctx, tx, in.Order.ID, "invoice_seen", map[string]any{"id": id, "effectKind": in.Effect, "cycle": in.Cycle, "invoice": in.InvoiceID, "sub": in.Subscription.Status,
			"licence": licence, "linked": in.Subscription.LicenseID != nil}); err != nil {
			return policy.InvoiceDecision{}, err
		}
		if how == "terminal" {
			return policy.InvoiceDecision{Action: policy.TerminalEffect, Code: "TERM_" + id, Task: policy.AdminTask{Title: "Look", Detail: "by " + id}}, nil
		}
		return policy.InvoiceDecision{Action: policy.ApplyEffect}, nil
	}
	p.RevalidateForIssuance = func(ctx context.Context, tx *tenancy.Tx, in policy.IssuanceInput) (policy.IssuanceVerdict, error) {
		how := script(in.Order.Metadata, "issue")
		if err := act(ctx, tx, in.Order.ID, "issue", how); err != nil {
			return policy.IssuanceVerdict{}, err
		}
		switch how {
		case "refuse":
			return policy.IssuanceVerdict{Code: "REFUSED_" + id, Audit: &policy.Audit{Action: "issue_blocked", Data: map[string]any{"by": id}}}, nil
		case "patch":
			return policy.IssuanceVerdict{OK: true, MetadataPatch: map[string]any{id: 1}}, nil
		case "patch_same":
			return policy.IssuanceVerdict{OK: true, MetadataPatch: map[string]any{"shared": id}}, nil
		}
		return policy.IssuanceVerdict{OK: true}, nil
	}
	p.OnReservationTransition = func(ctx context.Context, tx *tenancy.Tx, t reservation.Transition) error {
		order := t.Reservation.OrderID
		if t.To == reservation.Consumed {
			if err := act(ctx, tx, order, "transition", script(metadata(ctx, tx, order), "transition")); err != nil {
				return err
			}
		}
		return note(ctx, tx, order, "transition_seen", map[string]any{"id": id, "from": orNil(string(t.From)), "to": t.To, "cause": t.Cause})
	}
	p.ShapeResponse = func(ctx context.Context, tx *tenancy.Tx, in policy.ResponseInput) (*policy.ResponseOverride, error) {
		how := script(in.Order.Metadata, "shape")
		if how == "override" {
			state := "Odd"
			return &policy.ResponseOverride{Code: "SHAPED_" + id, State: &state}, nil
		}
		return nil, act(ctx, tx, in.Order.ID, "shape", how)
	}
	p.OnEntitlementReversal = func(ctx context.Context, tx *tenancy.Tx, in policy.ReversalInput) error {
		if err := act(ctx, tx, in.OrderID, "reversal", script(metadata(ctx, tx, in.OrderID), "reversal")); err != nil {
			return err
		}
		return note(ctx, tx, in.OrderID, "reversal_seen", map[string]any{"id": id, "reason": in.Reason, "operationId": in.OperationID})
	}
	p.CheckoutEligibility = func(_ context.Context, _ *tenancy.Tx, in policy.EligibilityInput) (*policy.Refusal, error) {
		var block struct{ Source any }
		_ = json.Unmarshal(in.Extension, &block)
		switch in.Intent.CouponCode {
		case "refuse-" + id:
			return &policy.Refusal{Status: 422, Code: "NO_" + id, Message: "not eligible", Extra: policy.Fields{{Key: "source", Value: block.Source}}}, nil
		case "badrefuse-" + id:
			return &policy.Refusal{Status: 400, Code: "NO_" + id, Message: "not eligible"}, nil
		case "throw-" + id:
			return nil, errors.New("eligibility failed")
		}
		return nil, nil
	}
	p.OnCheckoutOrder = func(ctx context.Context, tx *tenancy.Tx, in policy.CheckoutOrderInput) (policy.CheckoutOrderResult, error) {
		how := script(in.Order.Metadata, "checkout")
		number := func(n int64) *int64 { return &n }
		veto, refusal := &policy.Veto{Code: "V", Message: "checkout vetoed"}, &policy.Refusal{Status: 409, Code: "R", Message: "checkout refused"}
		switch how {
		case "veto":
			return policy.CheckoutOrderResult{Veto: veto}, nil
		case "refusal":
			return policy.CheckoutOrderResult{Refusal: refusal}, nil
		case "both":
			return policy.CheckoutOrderResult{Veto: veto, Refusal: refusal}, nil
		case "metadata":
			block := struct{ Source string }{"none"}
			_ = json.Unmarshal(in.Extension, &block)
			r := policy.CheckoutOrderResult{Metadata: map[string]any{id + "_key": block.Source}, Reserve: held(id), PriceAdjustment: &policy.PriceAdjustment{Code: "adj", Label: "Fee " + id, Amount: -50}}
			if id == "alpha" {
				r.ReplacePromotion = number(0)
			}
			return r, nil
		case "engine_key":
			return policy.CheckoutOrderResult{Metadata: map[string]any{"loyalty": 1}}, nil
		case "same_key":
			return policy.CheckoutOrderResult{Metadata: map[string]any{"shared": 1}}, nil
		case "replace":
			return policy.CheckoutOrderResult{ReplacePromotion: number(100)}, nil
		case "negative":
			return policy.CheckoutOrderResult{ReplacePromotion: number(-1)}, nil
		case "zero_adjustment":
			return policy.CheckoutOrderResult{PriceAdjustment: &policy.PriceAdjustment{Code: "adj", Label: "x"}}, nil
		case "blank_label":
			return policy.CheckoutOrderResult{PriceAdjustment: &policy.PriceAdjustment{Code: "adj", Label: " ", Amount: 5}}, nil
		}
		return policy.CheckoutOrderResult{}, act(ctx, tx, in.Order.ID, "checkout", how)
	}
	p.CheckoutReplay = func(_ context.Context, _ *tenancy.Tx, in policy.ReplayInput) (policy.ReplayDecision, error) {
		switch script(in.Existing.Metadata, "replay") {
		case "false":
			return policy.ReplayDecision{}, nil
		case "refuse":
			return policy.ReplayDecision{Refusal: policy.Refusal{Message: "no replay from " + string(in.Origin)}}, nil
		case "full":
			return policy.ReplayDecision{Refusal: policy.Refusal{Status: 409, Code: "C", Message: "m"}}, nil
		}
		return policy.ReplayDecision{Allow: true}, nil
	}
	p.LegacyFingerprint = func(_ context.Context, _ *tenancy.Tx, in policy.FingerprintInput) (string, error) {
		return script(in.Existing.Metadata, "fingerprint"), nil
	}
	return p
}
