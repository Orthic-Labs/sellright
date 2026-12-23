package refunds

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Line is one order line of a refund, in the field order the request fingerprint hashes.
type Line struct {
	OrderLineID string `json:"orderLineId"`
	Quantity    int64  `json:"quantity"`
	Restock     bool   `json:"restock"`
}

// EditLine attributes units an order edit removed to their line. They were never billed again, so they reserve no
// refundable units and touch no stock.
type EditLine struct {
	OrderLineID string `json:"orderLineId"`
	Quantity    int64  `json:"quantity"`
	Amount      int64  `json:"amount"`
}

// Request asks for one refund. IdempotencyKey names it: the same key is the same refund for good.
type Request struct {
	OrderID, Actor, IdempotencyKey string
	PaymentID                      string // "" when the order has one payment
	Amount                         *int64 // nil: the lines' money, or all that is left
	Lines                          []Line
	Restock                        bool
	ShippingAmount                 *int64 // counts only beside explicit or return lines
	Reason                         *string
	ReturnID                       string
	// CreditMerchandiseReturn takes goods back that were paid with store credit alone: no cash moves.
	CreditMerchandiseReturn bool
	// TestPaymentsOnly is set for an agent, never from a request body: the order must have been paid in test mode alone.
	TestPaymentsOnly bool
	// The order-edit fields are set by the engine, never from a request body.
	OrderEdit bool
	EditID    string
	EditLines []EditLine
}

func sortedLines[T any](lines []T, id func(T) string) []T {
	out := slices.Clone(lines)
	if out == nil {
		out = []T{}
	}
	slices.SortStableFunc(out, func(a, b T) int { return jsnum.CompareKeys(id(a), id(b)) })
	return out
}

// Fingerprint is stored on the attempt; a repeated key with another fingerprint is refused. legacy is the digest from
// before #475, which left the shipping amount out.
func (r Request) Fingerprint(legacy bool) (string, error) {
	v := struct {
		OrderID                 string     `json:"orderId"`
		PaymentID               *string    `json:"paymentId"`
		Amount                  *int64     `json:"amount"`
		Lines                   []Line     `json:"lines"`
		Restock                 bool       `json:"restock"`
		Reason                  *string    `json:"reason"`
		ReturnID                *string    `json:"returnId"`
		Source                  *string    `json:"source"`
		EditID                  string     `json:"editId,omitempty"`
		CreditMerchandiseReturn bool       `json:"creditMerchandiseReturn,omitempty"`
		EditLines               []EditLine `json:"editLines,omitempty"`
		ShippingAmount          int64      `json:"shippingAmount,omitempty"`
	}{OrderID: r.OrderID, PaymentID: null(r.PaymentID), Amount: r.Amount, Lines: sortedLines(r.Lines, func(l Line) string { return l.OrderLineID }), Restock: r.Restock,
		Reason: r.Reason, ReturnID: null(r.ReturnID), EditID: r.EditID, CreditMerchandiseReturn: r.CreditMerchandiseReturn}
	if r.OrderEdit {
		v.Source = gateway.Ptr(orderstate.EditRefundSource)
	}
	if len(r.EditLines) > 0 {
		v.EditLines = sortedLines(r.EditLines, func(l EditLine) string { return l.OrderLineID })
	}
	if !legacy && r.ShippingAmount != nil {
		v.ShippingAmount = *r.ShippingAmount
	}
	b, err := jsonx.Marshal(v)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}

// legacyShipping accepts the replay of an attempt from before #475: its digest never saw the shipping amount, so the
// refund it made has to have shipped exactly that amount.
func (r Request) legacyShipping(prior string, row *Refund) (bool, error) {
	if r.ShippingAmount == nil || *r.ShippingAmount == 0 || row == nil {
		return false, nil
	}
	old, err := r.Fingerprint(true)
	if err != nil || prior != old {
		return false, err
	}
	counted := int64(0)
	if (len(r.Lines) > 0 || r.ReturnID != "") && *r.ShippingAmount > 0 {
		counted = *r.ShippingAmount
	}
	return row.ShippingAmount != nil && *row.ShippingAmount == counted, nil
}

func (r Request) check() error {
	bad := func(m string) error { return refuse(http.StatusBadRequest, m) }
	switch {
	case r.IdempotencyKey == "" || jsnum.Len(r.IdempotencyKey) > 200:
		return bad("A refund idempotency key is required")
	case r.EditID != "" && !r.OrderEdit:
		return bad("Edit identity requires an order edit refund")
	case len(r.EditLines) > 0 && !r.OrderEdit:
		return bad("Edit refund lines require an order edit refund")
	}
	seen := map[string]bool{}
	for _, l := range r.EditLines {
		if l.OrderLineID == "" || l.Quantity < 1 || l.Amount < 0 || seen[l.OrderLineID] {
			return bad("Invalid order edit refund lines")
		}
		seen[l.OrderLineID] = true
	}
	if r.OrderEdit && (len(r.Lines) > 0 || r.ReturnID != "" || r.Restock || r.ShippingAmount != nil && *r.ShippingAmount != 0 || r.CreditMerchandiseReturn) {
		return conflict("Order edit refunds transfer money only")
	}
	return nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// LockKey is the advisory lock of every refund workflow of an order.
func LockKey(storeID, orderID string) string { return "refund:" + storeID + ":" + orderID }

// reserved is a refund whose row is committed and whose provider has not been asked yet.
type reserved struct {
	attemptID, currency string
	amount              int64
	payment             payment
	credit              bool // no cash moves, so no provider is asked
}

// Refund reserves the refund, asks the provider once with no transaction open, and records the answer. An unclear answer
// is not an error: the view says Pending.
func (s *Service) Refund(ctx context.Context, storeID string, in Request) (*View, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	var out *View
	err := s.DB.WithAdvisoryLocks(context.WithoutCancel(ctx), []string{LockKey(storeID, in.OrderID)}, func(ctx context.Context) (err error) {
		out, err = s.RefundLocked(ctx, storeID, in)
		return err
	})
	return out, err
}

// RefundLocked is Refund for a caller that already holds LockKey, such as an order edit.
func (s *Service) RefundLocked(ctx context.Context, storeID string, in Request) (*View, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx) // a closed browser must not leave a provider's answer unrecorded
	fingerprint, err := in.Fingerprint(false)
	if err != nil {
		return nil, err
	}
	var existing *View
	var hold *reserved
	slug := ""
	err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(in.OrderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
		existing, hold, slug = nil, nil, ""
		o, err := lockOrder(ctx, tx, in.OrderID)
		if err != nil {
			return err
		}
		if o == nil || o.deletedAt != nil {
			return refuse(http.StatusNotFound, "Order not found")
		}
		if in.TestPaymentsOnly { // before the replay: that can finish a refund too
			if err := assertTestPaymentsOnly(ctx, tx, in); err != nil {
				return err
			}
		}
		if orderstate.ReconciliationRequired(o.metadata) {
			return &reservation.ReconciliationRequiredError{}
		}
		allow := ""
		if in.OrderEdit {
			allow = in.EditID
		}
		var pending *PendingEditError
		if err := AssertNoPendingEdit(ctx, tx, o.id, allow); errors.As(err, &pending) {
			return conflict(err.Error())
		} else if err != nil {
			return err
		}
		prior, err := FindAttempt(ctx, tx, "idempotency_key = $2", "refund:"+in.IdempotencyKey)
		if err != nil {
			return err
		}
		if prior != nil {
			existing, slug, err = s.replay(ctx, tx, in, o, prior, fingerprint)
			return err
		}
		hold, err = s.reserve(ctx, tx, in, o, fingerprint)
		return err
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		s.stockChanged(slug)
		return existing, nil
	}
	result := s.ask(ctx, storeID, hold)
	// The provider may have moved money. The source waits a bounded time for the locks here and can fail; losing the
	// answer leaves only a Pending refund, but recording it must not depend on who else holds the order.
	var view *View
	err = s.Locker.WithLockedSet(ctx, storeID, orderSubject(in.OrderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
		if view, err = s.Finalize(ctx, tx, hold.attemptID, result); err != nil {
			return err
		}
		slug, err = storeSlug(ctx, tx)
		return err
	}, locks.MustCommit())
	if err != nil {
		return nil, err
	}
	if view.RefundState == gateway.Settled {
		s.stockChanged(slug)
	}
	return view, nil
}

// assertTestPaymentsOnly keeps real money out of an agent's reach. Every settled payment of the order must be a provider's
// test-mode payment, and no store credit may have paid for it: a refund would make that credit spendable again. A payment
// without a mode counts as live.
func assertTestPaymentsOnly(ctx context.Context, tx *tenancy.Tx, in Request) error {
	refused := refuse(http.StatusForbidden, "agents can refund only orders paid in test mode")
	paid, err := settledPayments(ctx, tx, in.OrderID, false)
	if err != nil {
		return err
	}
	if len(paid) == 0 || in.CreditMerchandiseReturn {
		return refused
	}
	for _, p := range paid {
		switch gateway.Method(p.method) {
		case gateway.Stripe, gateway.NMI, gateway.Sezzle:
		default:
			return refused
		}
		if gateway.Mode(deref(p.mode)) != gateway.Test {
			return refused
		}
	}
	var redeemed bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'REDEEM')", tx.StoreID(), in.OrderID).Scan(&redeemed); err != nil {
		return err
	}
	if redeemed {
		return refused
	}
	return nil
}

// replay answers a key that was used before. It finishes effects that were left open but never asks the provider again.
func (s *Service) replay(ctx context.Context, tx *tenancy.Tx, in Request, o *order, prior *Attempt, fingerprint string) (*View, string, error) {
	other := conflict("Idempotency key belongs to another refund")
	if prior.Operation != "refund" || prior.OrderID != o.id {
		return nil, "", other
	}
	row, err := FindRefund(ctx, tx, "attempt_id = $2", prior.ID)
	if err != nil {
		return nil, "", err
	}
	if prior.Fingerprint != fingerprint {
		if ok, err := in.legacyShipping(prior.Fingerprint, row); err != nil {
			return nil, "", err
		} else if !ok {
			return nil, "", other
		}
	}
	if row == nil {
		return nil, "", conflict("Refund reservation requires reconciliation")
	}
	stock := readStockEffects(row.Metadata)
	resumeCredit := prior.Method == creditMerchandise && row.State == gateway.Pending && text(fields(row.Metadata)["authority"]) == creditMerchandise
	resumeStock := row.State == gateway.Settled && stock != nil && stock.State == "pending"
	switch {
	case resumeCredit:
		_, err = s.Finalize(ctx, tx, prior.ID, gateway.RefundResult{State: gateway.Settled})
	case row.State == gateway.Settled && (orderstate.IsEditRefund(row.Metadata) || resumeStock || prior.Method == creditMerchandise):
		_, err = s.Finalize(ctx, tx, prior.ID, gateway.RefundResult{State: gateway.Settled, ProviderRef: row.ProviderRef})
	case row.State == gateway.Settled:
		err = s.restoreCredit(ctx, tx, row)
	}
	if err != nil {
		return nil, "", err
	}
	slug := ""
	if resumeCredit || resumeStock {
		if slug, err = storeSlug(ctx, tx); err != nil {
			return nil, "", err
		}
	}
	if row, err = FindRefund(ctx, tx, "id = $2", row.ID); err != nil {
		return nil, "", err
	}
	v, err := viewOf(ctx, tx, row)
	return v, slug, err
}

const creditMerchandise = "credit_merchandise"

func refundableState(st orderstate.State) bool {
	return st == orderstate.Paid || st == orderstate.PartiallyRefunded || st == orderstate.Cancelled
}

// reserve checks everything about the refund under the order's locks and writes its attempt, row and lines. Amounts that
// are reserved, pending or unclear all count against the payment, so staff working at the same time cannot refund more
// than was paid.
func (s *Service) reserve(ctx context.Context, tx *tenancy.Tx, in Request, o *order, fingerprint string) (*reserved, error) {
	creditReturn := in.CreditMerchandiseReturn && o.state == orderstate.Refunded
	if !refundableState(o.state) && !creditReturn && (in.PaymentID == "" || o.state == orderstate.PendingPayment) {
		return nil, conflict("Order is not refundable")
	}
	var returnReason *string
	if in.ReturnID != "" {
		var status string
		var refundID *string
		err := tx.QueryRow(ctx, "SELECT status::text, refund_id::text, reason FROM return_request WHERE id = $1 AND order_id = $2 AND store_id = $3 FOR UPDATE", in.ReturnID, o.id, tx.StoreID()).
			Scan(&status, &refundID, &returnReason)
		if err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
		if err != nil || !openReturn(status) || refundID != nil {
			return nil, conflict("Return already resolved")
		}
	}
	all, err := settledPayments(ctx, tx, o.id, true)
	if err != nil {
		return nil, err
	}
	var p *payment
	usable := 0
	for i := range all {
		if !all[i].duplicate() {
			usable++
			if in.PaymentID == "" {
				p = &all[i]
			}
		}
		if in.PaymentID != "" && all[i].id == in.PaymentID {
			p = &all[i]
		}
	}
	if in.PaymentID == "" && usable != 1 {
		p = nil
	}
	if p == nil {
		if usable > 1 {
			return nil, conflict("Select the payment to refund")
		}
		return nil, conflict("No settled payment to refund")
	}
	duplicate := p.duplicate()
	if !duplicate && !refundableState(o.state) && !creditReturn {
		return nil, conflict("Order is not refundable")
	}
	if duplicate && (len(in.Lines) > 0 || in.ReturnID != "" || in.Restock || in.ShippingAmount != nil && *in.ShippingAmount != 0) {
		return nil, conflict("A duplicate payment is refunded money-only (no lines, restock, return or shipping)")
	}
	refunds, err := queryRefunds(ctx, tx, "order_id = $2", o.id)
	if err != nil {
		return nil, err
	}
	available := p.amount
	reservedQty := map[string]int64{}
	for _, r := range refunds {
		if r.State == gateway.Failed {
			continue
		}
		if r.PaymentID == p.id {
			available -= r.Amount
		}
		if orderstate.IsEditRefund(r.Metadata) {
			continue
		}
		held, err := refundLines(ctx, tx, r.ID)
		if err != nil {
			return nil, err
		}
		for _, l := range held {
			reservedQty[l.orderLineID] += l.quantity
		}
	}
	lines, err := orderLines(ctx, tx, o.id, true)
	if err != nil {
		return nil, err
	}
	var selected []Line
	if !duplicate {
		selected = in.Lines
	}
	if in.ReturnID != "" {
		if selected, err = returnLines(ctx, tx, in.ReturnID); err != nil {
			return nil, err
		}
	}
	explicit := len(selected) > 0
	auto := !duplicate && !in.OrderEdit && !explicit && (in.Restock || in.Amount == nil || *in.Amount == available)
	if auto {
		if usable > 1 || in.Amount != nil && *in.Amount != available {
			return nil, conflict("Choose lines when restocking a partial refund")
		}
		for i := range lines {
			if n := refundableQuantity(&lines[i]) - reservedQty[lines[i].id]; n > 0 {
				selected = append(selected, Line{lines[i].id, n, in.Restock})
			}
		}
	}
	redeemed, redemptions, err := s.loadCredit(ctx, tx, in, o)
	if err != nil {
		return nil, err
	}
	var frozen *unitReturns
	var bases map[string]basis
	var units *selection
	err = func() (err error) {
		if redeemed != nil && (len(selected) > 0 || auto) {
			if units, err = selectUnits(o, lines, redeemed); err != nil {
				return err
			}
			if auto {
				selected = nil
				for _, l := range lines {
					if n := int64(len(units.available[l.id])); n > 0 {
						selected = append(selected, Line{l.id, n, in.Restock})
					}
				}
			}
			if len(selected) > 0 {
				if frozen, err = units.freeze(o, redeemed.Redemption.ID, selected); err != nil {
					return err
				}
			}
		}
		if len(selected) > 0 {
			bases, err = unitBases(o, lines, redeemed)
		}
		return err
	}()
	if err != nil {
		s.Log.Warn("refund unit basis refused", "orderId", o.id, "err", err)
		return nil, conflict("Refund unit basis, allocation or quantity requires reconciliation")
	}
	var items int64
	seen := map[string]bool{}
	rows := make([]refundLine, 0, len(selected)+len(in.EditLines))
	for _, l := range selected {
		row := findLine(lines, l.OrderLineID)
		if row == nil || seen[l.OrderLineID] || l.Quantity < 1 {
			return nil, conflict("Invalid or already reserved refund quantity")
		}
		left := refundableQuantity(row) - reservedQty[row.id]
		if units != nil {
			if open, ok := units.available[row.id]; ok {
				left = int64(len(open))
			}
		}
		if l.Quantity > left {
			return nil, conflict("Invalid or already reserved refund quantity")
		}
		seen[l.OrderLineID] = true
		b := bases[row.id]
		if f := frozen.line(row.id); f != nil && b.units != nil { // exactly the frozen units, not the first ones
			picked := basis{known: true, units: []int64{}}
			for _, position := range f.Positions {
				if position < int64(len(b.units)) {
					picked.units = append(picked.units, b.units[position])
				}
			}
			b = picked
		}
		amount, err := cashAmount(row, l.Quantity, b, redemptions > 0)
		if err != nil {
			return nil, conflict("Refund unit basis requires reconciliation")
		}
		items += amount
		rows = append(rows, refundLine{l.OrderLineID, l.Quantity, amount, l.Restock})
	}
	if len(in.EditLines) > 0 {
		var staged map[string]int64
		if in.EditID != "" {
			if staged, err = s.Edits.RemovedUnits(ctx, tx, o.id, in.EditID); err != nil {
				return nil, err
			}
		}
		for _, l := range in.EditLines {
			row := findLine(lines, l.OrderLineID)
			removable := int64(0)
			if staged != nil {
				removable = staged[l.OrderLineID]
			} else if row != nil {
				removable = row.editRemoved
			}
			if row == nil || l.Quantity > removable {
				return nil, conflict("Order edit refund line exceeds the units the edit removed")
			}
			items += l.Amount
			rows = append(rows, refundLine{l.OrderLineID, l.Quantity, l.Amount, false}) // the edit freed their stock already
		}
	}
	if in.OrderEdit && in.Amount != nil && items > *in.Amount {
		return nil, conflict("Order edit refund lines exceed the refund amount")
	}
	shipping := int64(0) // without explicit lines, what is left already includes the shipping
	if explicit && in.ShippingAmount != nil && *in.ShippingAmount > 0 {
		shipping = *in.ShippingAmount
	}
	amount := available
	switch {
	case in.Amount != nil:
		amount = *in.Amount
	case explicit:
		amount = items + shipping
	}
	currency := o.currency
	if p.currency != nil {
		currency = *p.currency
	}
	method, account, mode := p.method, "internal", "live"
	if p.account != nil {
		account = *p.account
	}
	if deref(p.mode) == "test" {
		mode = "test"
	}
	attempt := map[string]any{"originalProviderRef": p.providerRef, "refundId": "", "actor": in.Actor, "returnId": null(in.ReturnID)}
	metadata := map[string]any{"actor": in.Actor, "returnId": null(in.ReturnID), "effectsApplied": false}
	hold := &reserved{attemptID: newID(), currency: currency, amount: amount, payment: *p}
	if in.CreditMerchandiseReturn {
		if duplicate || in.OrderEdit || !explicit || amount != 0 || items != 0 || shipping != 0 || in.ShippingAmount != nil && *in.ShippingAmount != 0 || redemptions != 1 {
			return nil, conflict("Credit merchandise return requires explicit zero-cash allocated quantities")
		}
		if err := proveCreditReturn(redeemed, selected, frozen); err != nil {
			return nil, conflict("Credit merchandise allocation requires reconciliation")
		}
		held, err := lockAccount(ctx, tx, redeemed.Redemption.AccountCreditID)
		if err != nil {
			return nil, err
		}
		if held.currency != o.currency || p.currency != nil && *p.currency != "" && *p.currency != o.currency {
			return nil, conflict("Credit merchandise currency differs")
		}
		hold.credit = true
		method, account, mode = creditMerchandise, redeemed.Redemption.AccountCreditID, "internal"
		for _, m := range []map[string]any{attempt, metadata} {
			m["authority"], m["redemptionId"] = creditMerchandise, redeemed.Redemption.ID
		}
	} else if err := s.checkCash(ctx, tx, p, amount, available); err != nil {
		return nil, err
	} else if p.method == string(gateway.NMI) {
		env, err := gateway.RecordedEnvironment(p.gateway(), gateway.Mode(mode))
		if err != nil {
			return nil, err
		}
		attempt["nmiEnvironment"] = env
	}
	refundID := newID()
	attempt["refundId"] = refundID
	if len(selected) > 0 {
		stock := stockEffects{State: "pending", RequestDigest: fingerprint}
		if frozen != nil {
			stock.RequestDigest = frozen.RequestDigest
		}
		metadata["stockEffects"] = stock
	}
	if frozen != nil {
		metadata["creditUnitReturns"] = frozen
	}
	if in.OrderEdit {
		metadata["source"] = orderstate.EditRefundSource
	}
	attemptJSON, err := jsonx.Marshal(attempt)
	if err != nil {
		return nil, err
	}
	metadataJSON, err := jsonx.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO payment_attempt (id, store_id, order_id, payment_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, context)
		VALUES ($1, $2, $3, $4, 'refund', $5, $6, $7, $8, $9, $10, $11, $12::text::jsonb)`, hold.attemptID, tx.StoreID(), o.id, p.id, method, account, mode, amount, currency,
		"refund:"+in.IdempotencyKey, fingerprint, string(attemptJSON)); err != nil {
		return nil, err
	}
	reason := in.Reason
	if reason == nil {
		reason = returnReason
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refund (id, store_id, order_id, payment_id, attempt_id, amount, items_amount, shipping_amount, adjustment_amount, state, reason, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'Pending', $10, $11::text::jsonb)`, refundID, tx.StoreID(), o.id, p.id, hold.attemptID, amount, items, shipping,
		amount-items-shipping, reason, string(metadataJSON)); err != nil {
		return nil, err
	}
	if in.EditID != "" {
		if err := s.Edits.BindRefund(ctx, tx, o.id, in.EditID, refundID); err != nil {
			return nil, err
		}
	}
	for _, l := range rows {
		if _, err := tx.Exec(ctx, "INSERT INTO refund_line (store_id, refund_id, order_line_id, quantity, amount, restock) VALUES ($1, $2, $3, $4, $5, $6)",
			tx.StoreID(), refundID, l.orderLineID, l.quantity, l.amount, l.restock); err != nil {
			return nil, err
		}
	}
	if in.ReturnID != "" {
		if _, err := tx.Exec(ctx, "UPDATE return_request SET status = 'approved', refund_id = $3, updated_at = $4 WHERE id = $1 AND store_id = $2", in.ReturnID, tx.StoreID(), refundID, effects.Now()); err != nil {
			return nil, err
		}
	}
	return hold, nil
}

// loadCredit returns the credit evidence of an order paid with credit, and how many redemptions it has. The first refund
// of an imported order, even one of money only, first writes the proven placement onto the order: the proof is of the
// history as it was before that refund. The refund of a staged edit must not, because the edit keeps its own origin until
// it goes live.
func (s *Service) loadCredit(ctx context.Context, tx *tenancy.Tx, in Request, o *order) (*credit.Evidence, int, error) {
	e, err := credit.ReadEvidence(ctx, tx, o.id)
	if err != nil || e == nil {
		return nil, 0, err
	}
	for _, p := range e.Sources {
		if in.OrderEdit && in.EditID != "" && p.ID == in.EditID && orderstate.PendingEditStage(p.Settlement) {
			return e, 1, nil
		}
	}
	snapshot, e, err := credit.New(s.Locker, s.Log).AnchorImported(ctx, tx, o.id)
	o.pricingSnapshot = snapshot
	return e, 1, err
}

// checkCash refuses a refund the provider could not be asked for, before anything is reserved.
func (s *Service) checkCash(ctx context.Context, tx *tenancy.Tx, p *payment, amount, available int64) error {
	if amount < 1 || amount > available {
		return conflict("Refund exceeds the payment balance")
	}
	if !gateway.Supported(p.method) {
		return conflict("Payment method does not support refunds")
	}
	if _, err := s.Providers.Get(p.method); err != nil {
		return refuse(http.StatusServiceUnavailable, "Refunds of this payment method are not served by this engine")
	}
	switch m := gateway.Method(p.method); m {
	case gateway.NMI, gateway.Sezzle, gateway.Stripe:
		if !gateway.Mode(deref(p.mode)).Valid() {
			return conflict("Original payment mode is missing; reconcile it before refunding")
		}
		if m == gateway.Stripe {
			return nil
		}
		if deref(p.account) == "" {
			return conflict("Original merchant account is missing")
		}
		account, err := s.Accounts.Named(ctx, tx.StoreID(), m, *p.account, gateway.Mode(*p.mode))
		if err == nil {
			err = gateway.AssertEnvironment(account, p.gateway())
		}
		if err != nil {
			return refuse(http.StatusServiceUnavailable, "Original merchant account is unavailable")
		}
	}
	return nil
}

// ask sends the refund. The attempt id is the provider's idempotency key and, at Stripe, the mark a later lookup finds it
// by. Anything short of an answer is Pending.
func (s *Service) ask(ctx context.Context, storeID string, h *reserved) gateway.RefundResult {
	if h.credit {
		return gateway.RefundResult{State: gateway.Settled}
	}
	unclear := gateway.RefundResult{State: gateway.Pending, ErrorMessage: gateway.Ptr("Refund requires reconciliation")}
	p := h.payment
	in := gateway.RefundInput{ProviderRef: deref(p.providerRef), Amount: h.amount, Currency: h.currency, StripeMode: gateway.Mode(deref(p.mode)), StoreID: storeID,
		IdempotencyKey: h.attemptID}
	if m := gateway.Method(p.method); m == gateway.NMI || m == gateway.Sezzle {
		account, err := s.Accounts.Named(ctx, storeID, m, deref(p.account), gateway.Mode(deref(p.mode)))
		if err == nil {
			err = gateway.AssertEnvironment(account, p.gateway())
		}
		if err != nil {
			return unclear
		}
		in.Account = &account
	}
	provider, err := s.Providers.Get(p.method)
	if err != nil || provider == nil {
		return unclear
	}
	return provider.RefundPayment(ctx, in)
}

func openReturn(status string) bool {
	return status == "requested" || status == "approved" || status == "received"
}

func returnLines(ctx context.Context, tx *tenancy.Tx, returnID string) ([]Line, error) {
	rows, err := tx.Query(ctx, "SELECT order_line_id::text, quantity, restock FROM return_line WHERE return_id = $1 AND store_id = $2", returnID, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Line
	for rows.Next() {
		var l Line
		if err := rows.Scan(&l.OrderLineID, &l.Quantity, &l.Restock); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
