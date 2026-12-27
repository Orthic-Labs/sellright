package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// builtin maps every effect to its handler. A nil entry is an effect this build cannot run; admin_review never runs.
func (s *Service) builtin() map[EffectKind]handler {
	h := map[EffectKind]handler{}
	for _, k := range EffectKinds() {
		if run := s.handlerFor(k); run != nil {
			h[k] = s.quarantine(run)
		}
	}
	return h
}

func (s *Service) handlerFor(k EffectKind) handler {
	switch k {
	case LicenseIssue:
		return s.licenseIssue
	case LicenseExtend:
		return s.licenseExtend
	case EditReconcile:
		return s.editReconcile
	case LoyaltyEarn:
		if s.Rewards == nil {
			return nil
		}
		return s.loyaltyEarn
	case Notification:
		return s.notification
	case EntitlementReversal:
		return s.entitlementReversal
	case AdminReview:
		return nil
	default:
		panic("effect kind without a handler decision: " + string(k)) // a test walks EffectKinds
	}
}

func orderSubject(id string) locks.Subject { return locks.OrderSubject{OrderID: id} }

// quarantine wraps a handler so that every run, of old rows too, first locks the orders it touches and stops when one
// is an unreconciled import.
func (s *Service) quarantine(run handler) handler {
	return func(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
		var payload struct{ OrderID, StripeSubscriptionID string }
		_ = json.Unmarshal(e.Payload, &payload) // the handler reports an unreadable payload
		orders := map[string]bool{payload.OrderID: true}
		var subjects []locks.Subject
		linked, err := column(ctx, tx, "SELECT order_id::text FROM settlement_operation WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3 AND order_id IS NOT NULL",
			tx.StoreID(), e.OperationKind, e.OperationID)
		if err != nil {
			return outcome{}, err
		}
		for _, id := range linked {
			orders[id] = true
		}
		if payload.StripeSubscriptionID != "" {
			sub, err := loadSubscription(ctx, tx, payload.StripeSubscriptionID)
			if err != nil {
				return outcome{}, err
			}
			if sub != nil && sub.OrderID != nil {
				orders[*sub.OrderID] = true
			}
			if sub != nil && sub.LicenseID != nil {
				subjects = append(subjects, locks.CheckoutSubject{SourceLicenseID: *sub.LicenseID})
				owner, err := column(ctx, tx, "SELECT order_id::text FROM license WHERE store_id = $1 AND id = $2 AND order_id IS NOT NULL", tx.StoreID(), *sub.LicenseID)
				if err != nil {
					return outcome{}, err
				}
				for _, id := range owner {
					orders[id] = true
				}
			}
		}
		delete(orders, "")
		ids := sorted(orders)
		for _, id := range ids {
			subjects = append(subjects, orderSubject(id))
		}
		if len(subjects) == 0 {
			return run(ctx, tx, e)
		}
		if err := s.inlineCovered(ctx, tx, e.Kind, subjects); err != nil {
			return outcome{}, err
		}
		var out outcome
		err = s.Locker.WithLockedSetInTx(ctx, tx, subjects, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			for _, id := range ids {
				metadata, err := lockMetadata(ctx, tx, id)
				if err != nil {
					return err
				}
				if orderstate.ReconciliationRequired(metadata) {
					out = terminal(reservation.ReconciliationRequiredCode)
					return nil
				}
			}
			out, err = run(ctx, tx, e)
			return err
		})
		return out, err
	}
}

// underLocks runs fn with the subject's lock set, which inside quarantine is there already.
func (s *Service) underLocks(ctx context.Context, tx *tenancy.Tx, subject locks.Subject, fn func(context.Context, *tenancy.Tx, *locks.Held) (outcome, error)) (out outcome, err error) {
	err = s.Locker.WithLockedSetInTx(ctx, tx, []locks.Subject{subject}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		out, err = fn(ctx, tx, held)
		return err
	})
	return out, err
}

// inlineCovered checks that an effect running inside a settlement finds its locks in the set the settlement's caller
// took. Taking licence locks after order locks inverts the lock order and can deadlock two workflows, one of which has
// just moved money.
func (s *Service) inlineCovered(ctx context.Context, tx *tenancy.Tx, kind EffectKind, subjects []locks.Subject) error {
	if inline, _ := ctx.Value(inlineKey{}).(bool); !inline {
		return nil
	}
	switch kind {
	case LicenseIssue, LicenseExtend, EntitlementReversal:
	default: // these follow license_issue, whose new licence is in no set yet and is nobody else's to lock
		return nil
	}
	covered, err := s.Locker.Covers(ctx, tx, subjects)
	if err != nil || covered {
		return err
	}
	if s.StrictLockOrder {
		return fmt.Errorf("%w: %s", errLockOrder, kind)
	}
	s.Log.Error("inline effect takes locks its settlement does not hold", "effectKind", kind, "storeId", tx.StoreID())
	return nil
}

// notFulfillable stops an effect whose order was refunded or cancelled before the effect ran. nil lets it proceed.
func notFulfillable(ctx context.Context, tx *tenancy.Tx, orderID string) (*outcome, error) {
	metadata, err := lockMetadata(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	state, found, err := orderState(ctx, tx, orderID, false)
	if err != nil {
		return nil, err
	}
	var o outcome
	switch {
	case !found:
		o = terminal("order_missing")
	case orderstate.ReconciliationRequired(metadata):
		o = terminal(reservation.ReconciliationRequiredCode)
	case !state.InPaidLifecycle():
		o = terminal("order_state_" + string(state))
	default:
		return nil, nil
	}
	return &o, nil
}

func loadOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (o policy.Order, err error) {
	var state string
	o = policy.Order{ID: orderID, StoreID: tx.StoreID()}
	err = tx.QueryRow(ctx, `SELECT code, state::text, currency, grand_total, customer_id::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, orderID, tx.StoreID()).
		Scan(&o.Code, &state, &o.Currency, &o.GrandTotal, &o.CustomerID, &o.Metadata)
	if tenancy.NoRows(err) {
		return o, errors.New("Paid order context is missing")
	}
	if err != nil {
		return o, err
	}
	o.State, err = orderstate.Parse(state)
	return o, err
}

func loadSubscription(ctx context.Context, tx *tenancy.Tx, stripeID string) (*policy.Subscription, error) {
	sub := policy.Subscription{ID: stripeID}
	err := tx.QueryRow(ctx, "SELECT status::text, license_id::text, order_id::text FROM subscription WHERE store_id = $1 AND stripe_subscription_id = $2 LIMIT 1", tx.StoreID(), stripeID).
		Scan(&sub.Status, &sub.LicenseID, &sub.OrderID)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &sub, err
}

func subscriptionOrAbsent(sub *policy.Subscription, stripeID string) policy.Subscription {
	if sub == nil {
		return policy.Subscription{ID: stripeID, Status: "absent"}
	}
	return *sub
}

type licence struct {
	policy.License
	orderID, lineID *string
}

// loadLicence finds one licence by column, which must be a literal.
func loadLicence(ctx context.Context, tx *tenancy.Tx, column, id string) (*licence, error) {
	var l licence
	err := tx.QueryRow(ctx, "SELECT id::text, status::text, expires_at, updates_until, metadata, order_id::text, order_line_id::text FROM license WHERE store_id = $1 AND "+column+" = $2 LIMIT 1",
		tx.StoreID(), id).Scan(&l.ID, &l.Status, &l.ExpiresAt, &l.UpdatesUntil, &l.Metadata, &l.orderID, &l.lineID)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &l, err
}

// unavailable turns a policy that gave no answer into a bounded retry; every other error passes through.
func unavailable(o outcome, err error) (outcome, error) {
	var u *policy.UnavailableError
	if errors.As(err, &u) {
		return retry("policy_unavailable"), nil
	}
	return o, err
}

// issuanceGate asks the policies whether licences may be written now. stop is nil when they may. Money is recorded
// already and is not at stake.
func (s *Service) issuanceGate(ctx context.Context, tx *tenancy.Tx, held *locks.Held, e Effect, orderID string, link *SubscriptionLink) (patch map[string]any, stop *outcome, err error) {
	order, err := loadOrder(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	ask := func() (outcome, error) {
		if link != nil {
			sub, err := loadSubscription(ctx, tx, link.StripeSubscriptionID)
			if err != nil {
				return outcome{}, err
			}
			lic, err := loadLicence(ctx, tx, "order_id", orderID)
			if err != nil {
				return outcome{}, err
			}
			in := policy.InvoiceEffectInput{OperationID: e.OperationID, Effect: policy.Issuance, Cycle: policy.FirstCycle, InvoiceID: invoiceID(e),
				SubscriptionID: link.StripeSubscriptionID, Subscription: subscriptionOrAbsent(sub, link.StripeSubscriptionID), Order: &order, Held: held}
			if lic != nil {
				in.License = &lic.License
			}
			if o, err := s.authorizeInvoice(ctx, tx, e, in); err != nil || o.verdict != 0 {
				return o, err
			}
		}
		rows, err := policy.ReservationsOf(ctx, tx, orderID)
		if err != nil {
			return outcome{}, err
		}
		v, err := s.Policies.RevalidateForIssuance(ctx, tx, policy.IssuanceInput{Order: order, Reservations: rows, Held: held})
		if err != nil || v.OK {
			patch = v.MetadataPatch
			return outcome{}, err
		}
		if v.Audit != nil {
			if err := effects.Audit(ctx, tx, "system:policy", "order", orderID, v.Audit.Action, v.Audit.Data); err != nil {
				return outcome{}, err
			}
		}
		return terminal(v.Code), nil
	}
	o, err := unavailable(ask())
	if err != nil || o.verdict == 0 {
		return patch, nil, err
	}
	return nil, &o, nil
}

func invoiceID(e Effect) string {
	return strings.TrimPrefix(e.OperationID, string(StripeInvoicePaid)+":")
}

// authorizeInvoice returns a terminal outcome, with the policy's task on record, or the zero outcome to go ahead.
func (s *Service) authorizeInvoice(ctx context.Context, tx *tenancy.Tx, e Effect, in policy.InvoiceEffectInput) (outcome, error) {
	d, err := s.Policies.AuthorizeInvoiceEffect(ctx, tx, in)
	if err != nil || d.Action == policy.ApplyEffect {
		return outcome{}, err
	}
	return terminal(d.Code), effects.Audit(ctx, tx, "system:policy", "order_pending_effect", e.ID, "policy_admin_task",
		map[string]any{"title": d.Task.Title, "detail": d.Task.Detail, "code": d.Code, "effectKind": e.Kind, "operationId": e.OperationID})
}

func (s *Service) licenseIssue(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[LicenseIssuePayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	if p.Issue != nil && !*p.Issue { // a first invoice on an order that was paid before: link what exists
		return linkSubscription(ctx, tx, p, []any{})
	}
	if stop, err := notFulfillable(ctx, tx, p.OrderID); err != nil || stop != nil {
		return either(stop, err)
	}
	paidAt, err := parseTime(p.PaidAt)
	if err != nil {
		return outcome{}, errors.New("license_issue payload has no payment time")
	}
	return s.underLocks(ctx, tx, orderSubject(p.OrderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (outcome, error) {
		patch, stop, err := s.issuanceGate(ctx, tx, held, e, p.OrderID, p.Link)
		if err != nil || stop != nil {
			return either(stop, err)
		}
		issued, err := s.Effects.IssueLicences(ctx, tx, effects.Issue{OrderID: p.OrderID, CustomerID: p.CustomerID, PaidAt: paidAt})
		if err != nil {
			return outcome{}, err
		}
		if patch != nil {
			if err := effects.PatchLicences(ctx, tx, p.OrderID, patch); err != nil {
				return outcome{}, err
			}
		}
		return linkSubscription(ctx, tx, p, issued)
	})
}

func either(stop *outcome, err error) (outcome, error) {
	if stop == nil {
		return outcome{}, err
	}
	return *stop, err
}

// linkSubscription ties the order's licence to its subscription when the payload asks for it.
func linkSubscription(ctx context.Context, tx *tenancy.Tx, p LicenseIssuePayload, issued any) (outcome, error) {
	if p.Link == nil {
		return done(map[string]any{"issued": issued}), nil
	}
	lic, err := loadLicence(ctx, tx, "order_id", p.OrderID)
	if err != nil {
		return outcome{}, err
	}
	var id *string
	if lic != nil {
		id = &lic.ID
	}
	if _, err := tx.Exec(ctx, "UPDATE subscription SET license_id = $3, updated_at = $4 WHERE store_id = $1 AND stripe_subscription_id = $2",
		tx.StoreID(), p.Link.StripeSubscriptionID, id, effects.Now()); err != nil {
		return outcome{}, err
	}
	if id != nil {
		if err := linkLicence(ctx, tx, p.Link.OperationKind, p.Link.OperationID, *id); err != nil {
			return outcome{}, err
		}
	}
	return done(map[string]any{"issued": issued, "licenseId": id}), effects.Audit(ctx, tx, "stripe:webhook", "subscription", p.Link.StripeSubscriptionID,
		"subscription_activated", map[string]any{"orderId": p.OrderID, "licenseId": id})
}

// licenseExtend adds a cycle for a renewal invoice. A renewal that arrives before the first invoice linked a licence
// waits for it. A revoked licence is extended like any other: the customer paid, and revoking is a person's decision.
func (s *Service) licenseExtend(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[LicenseExtendPayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	sub, err := loadSubscription(ctx, tx, p.StripeSubscriptionID)
	if err != nil {
		return outcome{}, err
	}
	if sub == nil || sub.LicenseID == nil {
		o := retry("licence_not_linked")
		o.horizon = extendHorizon
		return o, nil
	}
	return s.underLocks(ctx, tx, locks.CheckoutSubject{SourceLicenseID: *sub.LicenseID}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (outcome, error) {
		return unavailable(s.extend(ctx, tx, held, e, p, *sub.LicenseID))
	})
}

func (s *Service) extend(ctx context.Context, tx *tenancy.Tx, held *locks.Held, e Effect, p LicenseExtendPayload, licenceID string) (outcome, error) {
	lic, err := loadLicence(ctx, tx, "id", licenceID)
	if err != nil {
		return outcome{}, err
	}
	if lic == nil {
		return terminal("licence_missing"), nil
	}
	sub, err := loadSubscription(ctx, tx, p.StripeSubscriptionID)
	if err != nil {
		return outcome{}, err
	}
	in := policy.InvoiceEffectInput{OperationID: e.OperationID, Effect: policy.RenewalExtension, Cycle: policy.Renewal, InvoiceID: p.InvoiceID,
		SubscriptionID: p.StripeSubscriptionID, Subscription: subscriptionOrAbsent(sub, p.StripeSubscriptionID), License: &lic.License, Held: held}
	if lic.orderID != nil {
		order, err := loadOrder(ctx, tx, *lic.orderID)
		if err != nil {
			return outcome{}, err
		}
		in.Order = &order
	}
	if o, err := s.authorizeInvoice(ctx, tx, e, in); err != nil || o.verdict != 0 {
		return o, err
	}
	var licenceDays, updateDays *int64
	if lic.lineID != nil {
		err := tx.QueryRow(ctx, `SELECT v.license_duration_days, v.updates_duration_days FROM order_line l JOIN product_variant v ON v.id = l.variant_id
			WHERE l.id = $1 AND l.store_id = $2 LIMIT 1`, *lic.lineID, tx.StoreID()).Scan(&licenceDays, &updateDays)
		if err != nil && !tenancy.NoRows(err) {
			return outcome{}, err
		}
	}
	// The new end counts from the licence's own end and the time of this run, not from Stripe's period.
	now := effects.Now()
	expires, updates := effects.ExtendEntitlement(lic.ExpiresAt, licenceDays, now), effects.ExtendEntitlement(lic.UpdatesUntil, updateDays, now)
	if _, err := tx.Exec(ctx, "UPDATE license SET expires_at = $3, updates_until = $4, updated_at = $5 WHERE id = $1 AND store_id = $2", lic.ID, tx.StoreID(), expires, updates, now); err != nil {
		return outcome{}, err
	}
	if p.NoOrder { // the subscription has no order; its money is in subscription_invoice_payment
		if err := effects.Audit(ctx, tx, "stripe:webhook", "subscription", p.StripeSubscriptionID, "subscription_renewal_no_order", map[string]any{"invoiceId": p.InvoiceID}); err != nil {
			return outcome{}, err
		}
	}
	return done(map[string]any{"licenseId": lic.ID, "expiresAt": isoOrNil(expires), "updatesUntil": isoOrNil(updates), "t": ISO(now)}),
		effects.Audit(ctx, tx, "stripe:webhook", "subscription", p.StripeSubscriptionID, "subscription_renewed",
			map[string]any{"licenseId": lic.ID, "expiresAt": isoOrNil(expires), "updatesUntil": isoOrNil(updates), "invoiceId": p.InvoiceID, "effectId": e.ID})
}

func isoOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ISO(*t)
}

// EditBalanceDue is why an edited order's new licences wait: the edit is not paid for yet.
const EditBalanceDue = "EDIT_BALANCE_DUE"

// editReconcile brings licences in line with an edited order. Revoking what the edit removed is never held back. New
// licences need a person or a payment behind the edit, a settled balance and the policies' consent, in that order.
func (s *Service) editReconcile(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[EditReconcilePayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	paidAt, err := parseTime(p.PaidAt)
	if err != nil {
		return outcome{}, errors.New("edit_reconcile payload has no payment time")
	}
	var out outcome
	err = s.Locker.WithLockedSetInTx(ctx, tx, []locks.Subject{orderSubject(p.OrderID)}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		stop, err := notFulfillable(ctx, tx, p.OrderID)
		if err != nil || stop != nil {
			out, err = either(stop, err)
			return err
		}
		approval, err := validApproval(ctx, tx, e, p)
		if err != nil {
			return err
		}
		var refused *outcome
		gate := func(ctx context.Context) (patch map[string]any, ok bool, err error) {
			if approval == nil {
				if refused, err = s.checkPrincipal(ctx, tx, e, p); err != nil || refused != nil {
					return nil, false, err
				}
			}
			// The live order decides: a later edit may have added a line nobody has paid for. This waits rather than
			// fails, so an approval already given stays good.
			order, err := loadOrder(ctx, tx, p.OrderID)
			if err != nil {
				return nil, false, err
			}
			if due, err := orderstate.AmountDue(ctx, tx, p.OrderID, order.GrandTotal); err != nil {
				return nil, false, err
			} else if due > 0 {
				o := retry(EditBalanceDue)
				refused = &o
				return nil, false, nil
			}
			patch, refused, err = s.issuanceGate(ctx, tx, held, e, p.OrderID, nil)
			return patch, refused == nil, err
		}
		issued, revoked, err := s.Effects.ReconcileLicences(ctx, tx, effects.Issue{OrderID: p.OrderID, CustomerID: p.CustomerID, PaidAt: paidAt, Gate: gate})
		if err != nil {
			return err
		}
		if refused != nil {
			out = *refused
			return nil
		}
		result := map[string]any{"issued": issued, "revoked": revoked}
		if approval != nil {
			result["issuanceApprovedBy"] = approval.AdminUserID
			if err := resolveReviews(ctx, tx, e, map[string]any{"action": "approved_issuance", "actor": approval.Email, "adminUserId": approval.AdminUserID,
				"effectId": e.ID, "at": ISO(effects.Now())}); err != nil {
				return err
			}
		}
		out = done(result)
		return nil
	})
	return out, err
}

// principal is who stands behind an edit: Human, Agent or unresolvedActor.
type principal struct {
	kind           ActorKind
	source, reason string
}

const unresolvedActor ActorKind = "unresolved"

// checkPrincipal refuses licences caused by an agent's edit, or by an edit whose author cannot be established. nil lets
// them through.
func (s *Service) checkPrincipal(ctx context.Context, tx *tenancy.Tx, e Effect, p EditReconcilePayload) (*outcome, error) {
	who, err := resolvePrincipal(ctx, tx, e, p)
	if err != nil {
		return nil, err
	}
	action, code := "", ""
	switch who.kind {
	case Human:
		return nil, nil
	case Agent:
		action, code = "agent_issuance_refused", AgentIssuanceRefused
	case unresolvedActor:
		action, code = "edit_issuance_held_unresolved_principal", EditPrincipalUnresolved
	default:
		return nil, fmt.Errorf("unknown edit actor kind %q", who.kind)
	}
	data := map[string]any{"operationId": e.OperationID, "effectId": e.ID}
	if who.source != "" {
		data["source"] = who.source
	}
	if who.reason != "" {
		data["reason"] = who.reason
	}
	o := terminal(code)
	return &o, effects.Audit(ctx, tx, "system:policy", "order", p.OrderID, action, data)
}

const principalAction = "edit_principal_resolved"

// resolvePrincipal uses what the edit recorded. A payment that cleared the balance is a person's act. An older effect
// that recorded nobody is traced to the edit's author once; the answer is kept, so a retry decides the same even if the
// staff account has changed since.
func resolvePrincipal(ctx context.Context, tx *tenancy.Tx, e Effect, p EditReconcilePayload) (principal, error) {
	if p.ActorKind != "" {
		return principal{kind: p.ActorKind, source: "payload"}, nil
	}
	if Kind(e.OperationKind) != OrderEditBalanceSettled {
		return principal{kind: Human}, nil
	}
	paid, err := column(ctx, tx, "SELECT payment_id::text FROM settlement_operation WHERE store_id = $1 AND operation_kind = $2 AND operation_id = $3 AND payment_id IS NOT NULL",
		tx.StoreID(), e.OperationKind, e.OperationID)
	if err != nil {
		return principal{}, err
	}
	if len(paid) > 0 {
		return principal{kind: Human}, nil
	}
	recorded, err := column(ctx, tx, `SELECT coalesce(data->>'kind', '') FROM audit_log WHERE store_id = $1 AND entity = 'order_pending_effect' AND entity_id = $2 AND action = $3 LIMIT 1`,
		tx.StoreID(), e.ID, principalAction)
	if err != nil {
		return principal{}, err
	}
	if len(recorded) > 0 {
		switch k := ActorKind(recorded[0]); k {
		case Human, Agent, unresolvedActor:
			return principal{kind: k, source: "recorded"}, nil
		}
	}
	who, err := lookupPrincipal(ctx, tx, e, p)
	if err != nil {
		return principal{}, err
	}
	data := map[string]any{"kind": who.kind, "editId": e.OperationID}
	if who.reason != "" {
		data["reason"] = who.reason
	}
	return who, effects.Audit(ctx, tx, "system:policy", "order_pending_effect", e.ID, principalAction, data)
}

var uuidShape = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func lookupPrincipal(ctx context.Context, tx *tenancy.Tx, e Effect, p EditReconcilePayload) (principal, error) {
	unknown := func(reason string) (principal, error) {
		return principal{unresolvedActor, "edit_actor", reason}, nil
	}
	if !uuidShape.MatchString(e.OperationID) {
		return unknown("operation_id_not_an_edit")
	}
	actors, err := column(ctx, tx, "SELECT coalesce(actor, '') FROM order_edit WHERE id = $1 AND store_id = $2 AND order_id = $3 LIMIT 1", e.OperationID, tx.StoreID(), p.OrderID)
	if err != nil {
		return principal{}, err
	}
	if len(actors) == 0 {
		return unknown("edit_not_found")
	}
	if actors[0] == "" {
		return unknown("edit_actor_missing")
	}
	kinds, err := column(ctx, tx, "SELECT kind FROM admin_user WHERE email = $1 LIMIT 1", jsnum.Lower(jsnum.Trim(actors[0])))
	if err != nil {
		return principal{}, err
	}
	if len(kinds) == 0 {
		return unknown("actor_not_an_admin")
	}
	switch k := ActorKind(kinds[0]); k {
	case Human, Agent:
		return principal{kind: k, source: "edit_actor"}, nil
	}
	return unknown("actor_kind_unknown")
}

// RevokeLicences ends every licence that an order issued, and the devices that use them.
func RevokeLicences(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	now := effects.Now()
	if _, err := tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = $3 WHERE store_id = $1 AND order_id = $2 AND status <> 'revoked'", tx.StoreID(), orderID, now); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'revoked', revoked_at = $3, updated_at = $3, generation = generation + 1
		WHERE store_id = $1 AND state = 'active' AND license_id IN (SELECT id FROM license WHERE store_id = $1 AND order_id = $2)`, tx.StoreID(), orderID, now)
	return err
}

// entitlementReversal ends the licences of an order whose money went back, wherever that was done, and tells the
// policies. The refund or chargeback is recorded.
func (s *Service) entitlementReversal(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[EntitlementReversalPayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	switch p.Reason {
	case policy.FullRefund, policy.Chargeback:
	default:
		return outcome{}, fmt.Errorf("unknown reversal reason %q", p.Reason)
	}
	return s.underLocks(ctx, tx, orderSubject(p.OrderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (outcome, error) {
		// The policies first: what they end in their own way is left alone after them.
		err := s.Policies.ReverseEntitlement(ctx, tx, policy.ReversalInput{OrderID: p.OrderID, Reason: p.Reason, OperationID: e.OperationID, Held: held})
		if err == nil {
			err = RevokeLicences(ctx, tx, p.OrderID)
		}
		return unavailable(done(map[string]any{"reason": p.Reason}), err)
	})
}

// loyaltyEarn posts points. On the gateway path it first gives a guest an account, or there would be nobody to credit;
// checkout does that in its notification, after its points.
func (s *Service) loyaltyEarn(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[LoyaltyEarnPayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	if stop, err := notFulfillable(ctx, tx, p.OrderID); err != nil || stop != nil {
		return either(stop, err)
	}
	switch p.Variant {
	case DeferredEdit:
		return done(nil), s.Rewards.SettleDeferredEditEarn(ctx, tx, p.OrderID)
	case Settle, Checkout:
	default:
		return outcome{}, fmt.Errorf("unknown loyalty variant %q", p.Variant)
	}
	in := PaidOrderRewards{OrderID: p.OrderID}
	var customer *string
	var placed *time.Time
	if err := tx.QueryRow(ctx, `SELECT o.customer_id::text, o.placed_at, s.name, s.currency, s.config FROM "order" o JOIN store s ON s.id = o.store_id WHERE o.id = $1 AND o.store_id = $2`,
		p.OrderID, tx.StoreID()).Scan(&customer, &placed, &in.StoreName, &in.StoreCurrency, &in.StoreConfig); err != nil {
		return outcome{}, err
	}
	switch {
	case placed != nil:
		in.PaidAt = *placed
	case p.PaidAt != "":
		if in.PaidAt, err = parseTime(p.PaidAt); err != nil {
			return outcome{}, errors.New("loyalty_earn payload has an unreadable payment time")
		}
	default:
		in.PaidAt = effects.Now()
	}
	if p.Variant == Settle {
		if err := s.Effects.BootstrapAccount(ctx, tx, p.OrderID, customer); err != nil {
			return outcome{}, err
		}
	}
	return done(nil), s.Rewards.PostPaidOrderRewards(ctx, tx, in)
}

func (s *Service) notification(ctx context.Context, tx *tenancy.Tx, e Effect) (outcome, error) {
	p, err := decode[NotificationPayload](e.Payload)
	if err != nil {
		return outcome{}, err
	}
	if stop, err := notFulfillable(ctx, tx, p.OrderID); err != nil || stop != nil {
		return either(stop, err)
	}
	switch p.Variant {
	case Settle:
		return done(nil), s.Effects.NotifySettled(ctx, tx, p.OrderID)
	case Checkout:
		guest := ""
		if p.GuestEmail != nil {
			guest = *p.GuestEmail
		}
		return done(nil), s.Effects.NotifyCheckout(ctx, tx, p.OrderID, guest, p.ItemCount)
	default:
		return outcome{}, fmt.Errorf("unknown notification variant %q", p.Variant)
	}
}
