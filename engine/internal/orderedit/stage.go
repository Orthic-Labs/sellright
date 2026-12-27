package orderedit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/storedrow"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// An edit of an order that was paid with credit is prepared first: added stock is reserved, everything else waits in the
// edit's row until its refund or payment settles. Then it is activated in one step, or, if anything no longer matches
// what was accepted, left for an operator. The money that moved is never undone.

// activation is what a prepared edit will write. Both engines read it.
type activation struct {
	Backorder    []string                          `json:"backorderVariantIds"`
	Options      PricingOptions                    `json:"pricingOptions"`
	BeforeOrder  json.RawMessage                   `json:"beforeOrder"`
	Variants     []*Variant                        `json:"variants"`
	Working      *workingOrder                     `json:"working"`
	PerLine      []money.ProjectedLine             `json:"perLine"`
	Origin       json.RawMessage                   `json:"origin"`
	Ordinary     json.RawMessage                   `json:"ordinary"`
	Indexes      map[string][]*int64               `json:"indexes"`
	UnitFacts    map[string]money.OrdinaryUnitFact `json:"ordinaryUnitFacts"`
	Predecessor  json.RawMessage                   `json:"predecessor"`
	UnitIDs      map[string][]string               `json:"unitIds"`
	Lineage      money.CreditLineage               `json:"lineage"`
	Targets      []money.FundingTargetLine         `json:"targets"`
	Deltas       []stockDelta                      `json:"stockDeltas"`
	Shipping     shippingPlan                      `json:"shipping"`
	IsPreOrder   bool                              `json:"isPreOrder"`
	TaxRate      int64                             `json:"taxRate"`
	TaxInclusive bool                              `json:"taxInclusive"`
	Store        storeFacts                        `json:"storeCtx"`
	StoreSlug    string                            `json:"storeSlug"`
	Recipient    *string                           `json:"recipient"`
	Actor        string                            `json:"actor"`
	Principal    settlement.ActorKind              `json:"principalKind"`
	Notify       bool                              `json:"notifyCustomer"`
	Reason       *string                           `json:"reason"`
	Changes      []string                          `json:"changes"`
	PromotionID  *string                           `json:"newPromoId"`
}

type storeFacts struct {
	Name     string          `json:"name"`
	Currency string          `json:"currency"`
	Config   json.RawMessage `json:"config"`
	StoreID  string          `json:"storeId"`
	AppKey   *string         `json:"appKey"`
}

func variantMap(vs []*Variant) map[string]*Variant {
	out := map[string]*Variant{}
	for _, v := range vs {
		out[v.ID] = v
	}
	return out
}

func soleApp(vs []*Variant) *string {
	var found *string
	for _, v := range vs {
		if value(v.AppKey) == "" {
			continue
		}
		if found != nil && *found != *v.AppKey {
			return nil
		}
		found = v.AppKey
	}
	return found
}

func (s *Service) prepare(ctx context.Context, tx *tenancy.Tx, in *Commit, pl *planner, chosen *Settlement, kind, fp string, refund *refundPlan) (*Result, error) {
	p, o := pl.plan, pl.order
	editID, lineIDs := newID(), map[string]string{}
	for _, l := range p.working.Lines {
		lineIDs[l.Key] = or(l.ID, "")
		if l.ID == nil {
			lineIDs[l.Key] = newID()
		}
	}
	m, err := pl.materialize(editID, lineIDs)
	if err != nil {
		return nil, err
	}
	funding, err := s.Credit.PrepareEdit(ctx, tx, o.ID, editID, m.targets, nil)
	if err != nil {
		return nil, err
	}
	if funding == nil || funding.Plan.RequestDigest != m.funding.RequestDigest || funding.Evidence.LedgerDigest != pl.evidence.LedgerDigest {
		return nil, conflict("PREVIEW_STALE", "Credit funding changed since preview.")
	}
	tender, back := max(0, p.balance.AmountDue), int64(0)
	if refund != nil {
		back = refund.amount
	}
	if kind == recordPayment {
		if or(chosen.Amount, tender) != tender {
			return nil, conflict("ORDER_EDIT_TENDER_INVALID", "Tender must equal accepted amount due.")
		}
		if err := s.mayRecord(ctx, tx, p.policyOrder(in.StoreID, m.priced.Totals.GrandTotal), "Payment is temporarily unavailable."); err != nil {
			return nil, err
		}
	}
	backorder, reserved, err := reserveStock(ctx, tx, p.deltas, p.variants, "Insufficient stock for added quantity.")
	if err != nil {
		return nil, err
	}
	if backorder == nil {
		backorder = []string{}
	}
	if reserved {
		s.published(tx, in.StoreSlug)
	}
	a := activation{Backorder: backorder, Options: p.options, BeforeOrder: o.row, Variants: p.variantList, Working: p.working, PerLine: p.perLine, Origin: p.credit.origin, Ordinary: m.ordinary.JSON, Indexes: m.indexes,
		UnitFacts: m.unitFacts, Predecessor: pl.snapshot.JSON, UnitIDs: m.unitIDs, Lineage: m.lineage, Targets: m.targets, Deltas: p.deltas, Shipping: p.shipping, IsPreOrder: p.isPreOrder, TaxRate: p.taxRate,
		TaxInclusive: p.taxInclusive, Store: storeFacts{p.store.name, o.Currency, p.store.config, in.StoreID, soleApp(p.variantList)}, StoreSlug: in.StoreSlug, Recipient: p.recipient, Actor: in.Actor,
		Principal: in.Principal, Notify: in.Notify, Reason: in.Reason, Changes: p.describe()}
	if a.Lineage.ConsumedUnitIDs == nil {
		a.Lineage.ConsumedUnitIDs = []string{}
	}
	if a.Deltas == nil {
		a.Deltas = []stockDelta{}
	}
	if p.promotion != nil {
		a.PromotionID = &p.promotion.id
	}
	proposal := money.EditProposal{EditID: editID, OrderID: o.ID, RequestFingerprint: fp, PreviewAcceptanceHash: p.acceptance, BeforeFingerprint: p.fingerprint, BeforeLedgerPrefixDigest: pl.evidence.LedgerDigest,
		PricingSnapshot: m.pricing, LineIDs: lineIDs, CouponCodes: p.working.CouponCodes, AppliedPromotionIDs: []string{}, RequestDigest: m.funding.RequestDigest, PostingKeys: []string{},
		Requirement: money.EditRequirement{Type: kind, Currency: o.Currency, RequiredTender: tender, RequiredRefund: back},
		Stock:       money.EditStockReceipt{Key: "order-edit:" + editID + ":stock", PositiveDeltas: []money.EditStockDelta{}}}
	for _, x := range p.stack.Result.Applied {
		if !slices.Contains(proposal.AppliedPromotionIDs, x.PromotionID) {
			proposal.AppliedPromotionIDs = append(proposal.AppliedPromotionIDs, x.PromotionID)
		}
	}
	if pl.keepsCredit() {
		proposal.AppliedPromotionIDs = append(proposal.AppliedPromotionIDs, pl.snapshot.SelectedCredit.PromotionID)
	}
	for _, x := range m.funding.Postings {
		proposal.PostingKeys = append(proposal.PostingKeys, x.IdempotencyKey)
	}
	for _, d := range p.deltas {
		if d.units > 0 {
			proposal.Stock.PositiveDeltas = append(proposal.Stock.PositiveDeltas, money.EditStockDelta{VariantID: d.variantID, Quantity: d.units})
		}
	}
	for _, part := range []struct {
		to   *json.RawMessage
		from any
	}{{&proposal.Lines, p.working.Lines}, {&proposal.FundingPlan, m.funding}, {&proposal.Activation, a}} {
		if *part.to, err = jsonx.Marshal(part.from); err != nil {
			return nil, err
		}
	}
	frozen, err := money.BuildEditProposal(proposal)
	if err != nil {
		return nil, err
	}

	st := outcome{"type": kind, "phase": money.EditReady, "status": map[string]string{refundNow: "pending", leaveDue: "due", sendPayLink: "sent", leaveCredit: "credit"}[kind]}
	if st["status"] == "" {
		st["status"] = "none"
	}
	if back > 0 {
		st["phase"], st["amount"], st["paymentId"] = money.EditAwaitingRefund, refund.amount, refund.paymentID
	} else if tender > 0 {
		st["phase"] = money.EditAwaitingTender
	}
	before, err := merged(p.before, map[string]any{"currentPricing": pl.snapshot.Snapshot, "storedOrder": o.row, "financialLines": rowsOf(p.lines, false), "storedFingerprint": p.fingerprint})
	if err != nil {
		return nil, err
	}
	after, err := merged(p.after, map[string]any{"removedUnits": p.removed, "proposal": frozen.JSON})
	if err != nil {
		return nil, err
	}
	if err := insertEdit(ctx, tx, in, editID, o.ID, fp, before, after, p.balance.AmountDue, st); err != nil {
		return nil, err
	}
	out := &Result{EditID: editID, Code: o.Code, PreviousGrandTotal: o.GrandTotal, Balance: p.balance.AmountDue}
	switch {
	case kind == recordPayment:
		err = s.recordStagedTender(ctx, tx, in, o, chosen, editID, tender, fp)
	case st["phase"] == money.EditReady:
		_, err = s.activate(ctx, tx, match{orderID: o.ID})
	case kind == sendPayLink:
		token := value(o.ReceiptToken)
		if o.ReceiptToken == nil {
			token = newToken()
			if _, err := tx.Exec(ctx, `UPDATE "order" SET receipt_token = $3 WHERE store_id = $1 AND id = $2`, tx.StoreID(), o.ID, token); err != nil {
				return nil, err
			}
		}
		out.EmailQueued, err = s.Mail.BalanceDue(ctx, tx, BalanceDueMail{To: *p.recipient, Code: o.Code, Currency: o.Currency, AppKeys: appKeys(p.variantList), AmountDue: tender, PayToken: token,
			DedupeKey: "order_balance_due:" + editID})
	}
	if err != nil {
		return nil, err
	}
	return out, s.answer(ctx, tx, o.ID, editID, out)
}

// answer reads back what the edit and the order came to.
func (s *Service) answer(ctx context.Context, tx *tenancy.Tx, orderID, editID string, out *Result) error {
	edit, err := loadEdit(ctx, tx, "id = $2", editID)
	if err != nil {
		return err
	}
	o, err := loadOrder(ctx, tx, "t.id", orderID, false)
	if err != nil {
		return err
	}
	out.Settlement, out.State, out.GrandTotal = readOutcome(edit.settlement), o.State, o.GrandTotal
	out.AmountDue, err = orderstate.AmountDue(ctx, tx, orderID, o.GrandTotal)
	return err
}

func (s *Service) recordStagedTender(ctx context.Context, tx *tenancy.Tx, in *Commit, o *orderRow, chosen *Settlement, editID string, amount int64, fp string) error {
	var attemptID string
	ref := "manual:" + editID
	if err := tx.QueryRow(ctx, `INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, provider_ref, status)
		VALUES ($1, $2, 'charge', 'manual', 'manual', 'test', $3, $4, $5, $6, $7, 'processing') RETURNING id::text`,
		tx.StoreID(), o.ID, amount, o.Currency, "order-edit:"+editID+":tender", fp, ref).Scan(&attemptID); err != nil {
		return err
	}
	if err := s.BindTender(ctx, tx, o.ID, editID, attemptID); err != nil {
		return err
	}
	metadata, err := jsonx.Marshal(map[string]any{"gateway": map[string]string{"accountId": "manual", "mode": "test"}, "manual": in.manualFacts(chosen, editID)})
	if err != nil {
		return err
	}
	if _, err := s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.ID, Method: "manual", Amount: &amount, EditID: editID, PaymentAttemptID: &attemptID,
		Result: gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref, Metadata: metadata}}); err != nil {
		return err
	}
	var paymentID *string
	err = tx.QueryRow(ctx, "SELECT id::text FROM payment WHERE store_id = $1 AND order_id = $2 AND method = 'manual' AND provider_ref = $3 AND gateway_account = 'manual' AND gateway_mode = 'test' LIMIT 1",
		tx.StoreID(), o.ID, ref).Scan(&paymentID)
	if err != nil && !tenancy.NoRows(err) {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE payment_attempt SET status = 'settled', payment_id = $3, result = '{"state": "Settled"}', updated_at = $4 WHERE store_id = $1 AND id = $2`, tx.StoreID(), attemptID, paymentID,
		effects.Now()); err != nil {
		return err
	}
	if paymentID != nil {
		_, err = s.activate(ctx, tx, match{orderID: o.ID, paymentID: *paymentID, attemptID: attemptID})
	}
	return err
}

type stagedEdit struct {
	*editRow
	proposal  *money.EditProposal
	state     outcome
	amendment json.RawMessage
}

func (e *stagedEdit) settled() (s money.EditStageSettlement, err error) {
	return s, json.Unmarshal(e.settlement, &s)
}

func invalidStage(message string) error { return conflict("ORDER_EDIT_STAGE_INVALID", message) }

// staged reads a prepared edit with its row locked. Without an id it is the order's pending one. nil is none.
func staged(ctx context.Context, tx *tenancy.Tx, orderID, editID string) (*stagedEdit, error) {
	rows, err := tx.Query(ctx, "SELECT "+editColumns+" FROM order_edit WHERE store_id = $1 AND order_id = $2 FOR UPDATE", tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found *editRow
	for rows.Next() {
		var e editRow
		if err := rows.Scan(e.fields()...); err != nil {
			return nil, err
		}
		if found == nil && (e.id == editID || editID == "" && orderstate.PendingEditStage(e.settlement)) {
			found = &e
		}
	}
	if err := rows.Err(); err != nil || found == nil {
		return nil, err
	}
	after := members(found.after)
	raw, ok := after["proposal"]
	if !ok {
		return nil, nil
	}
	p, err := money.ReadEditProposal(raw)
	if err != nil {
		return nil, err
	}
	if p.EditID != found.id || p.OrderID != found.orderID || p.RequestFingerprint != found.fingerprint {
		return nil, invalidStage("Prepared edit identity differs.")
	}
	return &stagedEdit{found, p, readOutcome(found.settlement), after["settlementAmendment"]}, nil
}

// RemovedUnits is what an accepted edit that is not live yet will take away, by order line.
func (s *Service) RemovedUnits(ctx context.Context, tx *tenancy.Tx, orderID, editID string) (map[string]int64, error) {
	e, err := staged(ctx, tx, orderID, editID)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, invalidStage("Prepared edit is absent.")
	}
	out := map[string]int64{}
	for _, u := range removedOf(e.after) {
		out[u.OrderLineID] = u.Quantity
	}
	return out, nil
}

// PreparedTender is what the staged edit still has to be paid, or nil.
func (s *Service) PreparedTender(ctx context.Context, tx *tenancy.Tx, orderID string) (*payments.Tender, error) {
	return PreparedTender(ctx, tx, orderID)
}

// PreparedTender is Service.PreparedTender for a caller that has no Service. It locks the order's edits.
func PreparedTender(ctx context.Context, tx *tenancy.Tx, orderID string) (*payments.Tender, error) {
	e, err := staged(ctx, tx, orderID, "")
	if err != nil || e == nil || e.state.text("phase") != money.EditAwaitingTender {
		return nil, err
	}
	return &payments.Tender{EditID: e.id, Currency: e.proposal.Requirement.Currency, Amount: e.proposal.Requirement.RequiredTender}, nil
}

// BindTender ties a payment attempt to the edit. An earlier attempt must have failed or been replaced by this one.
func (s *Service) BindTender(ctx context.Context, tx *tenancy.Tx, orderID, editID, attemptID string) error {
	e, err := staged(ctx, tx, orderID, editID)
	if err != nil {
		return err
	}
	if e == nil || e.state.text("phase") != money.EditAwaitingTender {
		return invalidStage("Prepared tender is absent.")
	}
	want := e.proposal.Requirement
	var fits bool
	err = tx.QueryRow(ctx, "SELECT coalesce(order_id = $3 AND operation IN ('charge', 'session', 'intent') AND currency = $4 AND amount = $5, false) FROM payment_attempt WHERE store_id = $1 AND id = $2",
		tx.StoreID(), attemptID, orderID, want.Currency, want.RequiredTender).Scan(&fits)
	if err != nil && !tenancy.NoRows(err) {
		return err
	}
	if !fits {
		return conflict("ORDER_EDIT_TENDER_INVALID", "Tender differs from accepted edit.")
	}
	if prior := e.state.text("paymentAttemptId"); prior != "" && prior != attemptID {
		over, err := exists(ctx, tx, "SELECT 1 FROM payment_attempt WHERE store_id = $1 AND id = $2 AND (status = 'failed' OR status = 'cancelled' AND result->>'superseded_by' = $3)", tx.StoreID(), prior, attemptID)
		if err != nil {
			return err
		}
		if !over {
			return conflict("ORDER_EDIT_TENDER_PENDING", "Previous tender remains unresolved.")
		}
	}
	return storeOutcome(ctx, tx, e.id, e.state.with(outcome{"paymentAttemptId": attemptID}))
}

// BindRefund ties the reserved refund to the edit that asked for it.
func (s *Service) BindRefund(ctx context.Context, tx *tenancy.Tx, orderID, editID, refundID string) error {
	e, err := staged(ctx, tx, orderID, editID)
	if err != nil {
		return err
	}
	if e == nil || e.state.text("phase") != money.EditAwaitingRefund {
		return invalidStage("Prepared refund is absent.")
	}
	want := e.proposal.Requirement
	fits, err := exists(ctx, tx, `SELECT 1 FROM refund r JOIN payment p ON p.store_id = r.store_id AND p.id = r.payment_id WHERE r.store_id = $1 AND r.id = $2 AND r.order_id = $3 AND p.currency = $4 AND r.amount = $5
		AND r.payment_id::text = $6`, tx.StoreID(), refundID, orderID, want.Currency, want.RequiredRefund, e.state.text("paymentId"))
	if err != nil {
		return err
	}
	if !fits {
		return conflict("ORDER_EDIT_REFUND_INVALID", "Refund differs from accepted edit.")
	}
	if prior := e.state.text("refundId"); prior != "" && prior != refundID {
		failed, err := exists(ctx, tx, "SELECT 1 FROM refund WHERE store_id = $1 AND id = $2 AND state = 'Failed'", tx.StoreID(), prior)
		if err != nil {
			return err
		}
		if !failed {
			return conflict("ORDER_EDIT_REFUND_PENDING", "Previous refund remains unresolved.")
		}
	}
	return storeOutcome(ctx, tx, e.id, e.state.with(outcome{"refundId": refundID}))
}

// match says which edit a settled refund or payment belongs to. Without either it is the order's pending edit.
type match struct{ orderID, refundID, attemptID, paymentID string }

// ActivatePreparedOrderEdit makes the edit live once its payment settled.
func (s *Service) ActivatePreparedOrderEdit(ctx context.Context, tx *tenancy.Tx, in settlement.EditActivation) (bool, error) {
	return s.activate(ctx, tx, match{orderID: in.OrderID, paymentID: in.PaymentID, attemptID: value(in.PaymentAttemptID)})
}

// ActivateForRefund makes the edit live once its refund settled.
func (s *Service) ActivateForRefund(ctx context.Context, tx *tenancy.Tx, orderID, refundID string) error {
	_, err := s.activate(ctx, tx, match{orderID: orderID, refundID: refundID})
	return err
}

// activate writes a prepared edit to the order. A proof that fails is not an error: the money has moved, so the edit is
// marked for an operator and the caller's transaction goes on.
func (s *Service) activate(ctx context.Context, tx *tenancy.Tx, m match) (live bool, err error) {
	var metadata json.RawMessage
	err = tx.QueryRow(ctx, `SELECT coalesce(metadata, 'null') FROM "order" WHERE store_id = $1 AND id = $2 FOR UPDATE`, tx.StoreID(), m.orderID).Scan(&metadata)
	if err != nil && !tenancy.NoRows(err) {
		return false, err
	}
	if orderstate.ReconciliationRequired(metadata) {
		return false, nil
	}
	where, args := "", []any{tx.StoreID(), m.orderID}
	if m.refundID != "" {
		where, args = " AND settlement->>'refundId' = $3", append(args, m.refundID)
	} else if m.attemptID != "" {
		where, args = " AND settlement->>'paymentAttemptId' = $3", append(args, m.attemptID)
	}
	rows, err := tx.Query(ctx, "SELECT id::text, settlement FROM order_edit WHERE store_id = $1 AND order_id = $2 AND settlement IS NOT NULL"+where, args...)
	if err != nil {
		return false, err
	}
	editID := ""
	var before json.RawMessage
	for rows.Next() {
		var id string
		var st json.RawMessage
		if err := rows.Scan(&id, &st); err != nil {
			rows.Close()
			return false, err
		}
		if editID == "" && (where != "" || orderstate.PendingEditStage(st)) {
			editID, before = id, st
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || editID == "" {
		return false, err
	}
	err = locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		live, err = s.goLive(ctx, tx, m, editID)
		return err
	})
	if err == nil {
		return live, nil
	}
	if ctx.Err() != nil {
		return false, err
	}
	code := "ACTIVATION_PROOF_FAILED"
	if e := new(Error); errors.As(err, &e) {
		code = e.Code
	}
	s.Log.Error("order edit activation needs reconciliation", "err", err, "editId", editID)
	if err := storeOutcome(ctx, tx, editID, readOutcome(before).with(outcome{"status": "reconciliation_required", "message": "Settled payment requires edit activation reconciliation."})); err != nil {
		return false, err
	}
	return false, effects.Audit(ctx, tx, "system", "order", m.orderID, "edit_activation_reconciliation", map[string]any{"editId": editID, "errorCode": code})
}

func differs(what string) error { return errors.New("orderedit: " + what) }

func (s *Service) goLive(ctx context.Context, tx *tenancy.Tx, m match, editID string) (bool, error) {
	e, err := staged(ctx, tx, m.orderID, editID)
	if err != nil {
		return false, err
	}
	if e == nil {
		return false, differs("the prepared proposal is absent")
	}
	st, err := e.settled()
	if err != nil {
		return false, err
	}
	var a activation
	if err := json.Unmarshal(e.proposal.Activation, &a); err != nil {
		return false, err
	}
	evidence, err := credit.ReadEvidence(ctx, tx, m.orderID)
	if err != nil {
		return false, err
	}
	facts := money.EditActivationFacts{Settlement: st, Amendment: e.amendment}
	if st.Phase == money.EditActivated {
		return true, s.alreadyLive(ctx, tx, e, &a, facts, evidence)
	}
	req, amendment, err := money.EffectiveEditRequirement(e.proposal, e.amendment)
	if err != nil {
		return false, err
	}
	o, err := loadOrder(ctx, tx, "t.id", m.orderID, false)
	if err != nil {
		return false, err
	}
	if o == nil || evidence == nil {
		return false, differs("the prepared redemption is absent")
	}
	if ready, err := s.moneyFacts(ctx, tx, m, st, req, &facts); err != nil || !ready {
		return false, err
	}
	if facts.BeforeFingerprint, err = frozenFingerprint(ctx, tx, o, &a, evidence, e, st.RefundID); err != nil {
		return false, err
	}
	facts.LedgerPrefix = evidence.LedgerDigest
	if _, err := money.CheckEditActivation(e.proposal, facts); err != nil {
		return false, err
	}

	posted, err := s.Credit.PostEdit(ctx, tx, m.orderID, editID, a.Targets)
	if err != nil {
		return false, err
	}
	if posted == nil {
		return false, differs("the prepared funding is absent")
	}
	mine, err := fingerprint(posted.Plan)
	if err != nil {
		return false, err
	}
	if accepted, err := money.EditStoredFingerprint(e.proposal.FundingPlan); err != nil || accepted != mine {
		return false, errors.Join(err, differs("the funding plan is not the accepted one"))
	}
	after, err := credit.ReadEvidence(ctx, tx, m.orderID)
	if err != nil {
		return false, err
	}
	if !postedExactly(evidence, after, posted.Plan) {
		return false, differs("the posted funding is not the planned one")
	}
	predecessor, err := money.RestoreCurrentPricing(a.Predecessor)
	if err != nil {
		return false, err
	}
	pricing, err := money.BuildCurrentCreditPricingSnapshot(money.BuildCreditPricingInput{Origin: a.Origin, Ordinary: a.Ordinary, CouponCodes: e.proposal.CouponCodes, Evidence: after.CreditEvidence, Sources: after.Sources,
		OriginalUnitIndexes: a.Indexes, OrdinaryUnitFacts: a.UnitFacts, UnitIDs: a.UnitIDs, Predecessor: predecessor, SourceCustody: predecessor.SourceCustody, Lineage: a.Lineage})
	if err != nil {
		return false, err
	}
	if err := sameEconomics(pricing, e.proposal.PricingSnapshot); err != nil {
		return false, err
	}

	if released, err := s.releaseStock(ctx, tx, a.Deltas); err != nil {
		return false, err
	} else if released {
		s.published(tx, a.StoreSlug)
	}
	var priced pricedCredit
	if err := json.Unmarshal(pricing, &priced); err != nil {
		return false, err
	}
	a.Working.CouponCodes = e.proposal.CouponCodes
	c := &change{order: o, working: a.Working, lineIDs: e.proposal.LineIDs, variants: variantMap(a.Variants), backorder: a.Backorder, applied: e.proposal.AppliedPromotionIDs, promotionID: a.PromotionID,
		totals: priced.Totals, pricing: pricing, shipping: a.Shipping, isPreOrder: a.IsPreOrder, receipt: o.ReceiptToken, actor: a.Actor, rewriteAll: true}
	for _, l := range a.Working.Lines {
		i := slices.IndexFunc(a.PerLine, func(p money.ProjectedLine) bool { return p.Key == l.Key })
		if i < 0 {
			return false, differs("a line has no price")
		}
		c.perLine = append(c.perLine, a.PerLine[i])
	}
	if err := c.write(ctx, tx); err != nil {
		return false, err
	}

	digest, err := money.CreditPricingSnapshotDigest(pricing)
	if err != nil {
		return false, err
	}
	note := map[string]string{leaveCredit: "credit"}[req.Type]
	if note == "" {
		note = "none"
	}
	done := e.state.with(outcome{"status": note, "phase": money.EditActivated, "activationReceipt": money.EditReceipt{ProposalDigest: e.proposal.ProposalDigest, RequestDigest: e.proposal.RequestDigest, PostingKeys: e.proposal.PostingKeys,
		ActivatedAt: storedrow.ISO(effects.Now()), ActivatedSnapshotHash: digest, AmendmentDigest: amendment}})
	if req.RequiredRefund > 0 {
		done["status"] = "settled"
	} else if req.RequiredTender > 0 {
		done["status"] = "recorded"
	}
	delete(done, "message") // of an edit that an operator had to finish
	if err := storeOutcome(ctx, tx, editID, done); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, "UPDATE order_edit SET after = jsonb_set(after, '{activatedPricingSnapshot}', $3::text::jsonb) WHERE store_id = $1 AND id = $2", tx.StoreID(), editID, string(pricing)); err != nil {
		return false, err
	}
	return true, s.finish(ctx, tx, e, &a, c)
}

func sameEconomics(pricing, accepted json.RawMessage) error {
	x, err := money.CreditEconomicsDigest(pricing)
	if err != nil {
		return err
	}
	y, err := money.CreditEconomicsDigest(accepted)
	if err == nil && x != y {
		err = differs("the activated pricing is not the accepted one")
	}
	return err
}

// frozenFingerprint is the plan's fingerprint of the order. The settlement itself may have moved its state, its time and
// its receipt token; nothing else.
func frozenFingerprint(ctx context.Context, tx *tenancy.Tx, o *orderRow, a *activation, evidence *credit.Evidence, e *stagedEdit, refundID *string) (string, error) {
	row, before := members(o.row), members(a.BeforeOrder)
	for _, k := range []string{"state", "updatedAt", "receiptToken"} {
		row[k] = before[k]
	}
	lines, err := loadLines(ctx, tx, o.ID)
	if err != nil {
		return "", err
	}
	usage, err := storedrow.Query(ctx, tx, "promotion_usage", "t.store_id = $1 AND t.order_id = $2", tx.StoreID(), o.ID)
	if err != nil {
		return "", err
	}
	codes := append([]string{}, o.CouponCodes...)
	if len(codes) == 0 {
		if codes, err = legacyCodes(ctx, tx, o); err != nil {
			return "", err
		}
	}
	own, err := ownRefunds(ctx, tx, e.editRow, refundID)
	if err != nil {
		return "", err
	}
	refunds, err := money.EditRefundsDigest(evidence.Refunds, own)
	if err != nil {
		return "", err
	}
	variants := []json.RawMessage{}
	for _, v := range a.Variants {
		variants = append(variants, v.row)
	}
	facts := map[string]any{"order": row, "lines": sortedByID(rowsOf(lines, true)), "couponCodes": codes, "usage": sortedByID(usage), "variants": sortedByID(variants), "refundPrefixDigest": refunds}
	// Adjustments made at the same moment used to be hashed as the rows lay on disk. Edits prepared then must still match.
	print := ""
	for _, order := range []string{"t.created_at, t.id", "t.created_at"} {
		if facts["adjustments"], err = storedrow.Query(ctx, tx, "order_adjustment", "t.order_id = $1 ORDER BY "+order, o.ID); err != nil {
			return "", err
		}
		if print, err = fingerprint(facts); err != nil || print == e.proposal.BeforeFingerprint {
			break
		}
	}
	return print, err
}

// attemptsOf selects the attempts a at an edit's refund: the commit's own, whose key is $n, and its retries.
func attemptsOf(n string) string {
	return "(a.idempotency_key = " + n + " OR starts_with(a.idempotency_key, " + n + " || ':retry:'))"
}

// retried reports whether staff have asked for this edit's refund again.
func (e *editRow) retried(ctx context.Context, tx *tenancy.Tx) (bool, error) {
	return exists(ctx, tx, "SELECT 1 FROM payment_attempt WHERE store_id = $1 AND starts_with(idempotency_key, $2)", tx.StoreID(), e.refundKey()+":retry:")
}

func (e *editRow) refundKey() string { return "refund:order-edit:" + or(e.key, "null") }

// ownRefunds are the refund the edit is bound to and those of its attempts that the provider refused.
func ownRefunds(ctx context.Context, tx *tenancy.Tx, e *editRow, bound *string) (map[string]bool, error) {
	ids, err := texts(ctx, tx, "SELECT r.id::text FROM refund r JOIN payment_attempt a ON a.id = r.attempt_id WHERE r.store_id = $1 AND r.order_id = $2 AND r.state = 'Failed' AND a.order_id = $2 AND "+attemptsOf("$3"),
		tx.StoreID(), e.orderID, e.refundKey())
	if err != nil {
		return nil, err
	}
	own := map[string]bool{}
	for _, id := range ids {
		own[id] = true
	}
	if bound != nil {
		own[*bound] = true
	}
	return own, nil
}

type tenderRow struct {
	id, orderID, method, account, mode, currency string
	amount                                       int64
	providerRef, paymentID                       *string
}

type paidRow struct {
	state, orderID, method       string
	currency, account, mode, ref *string
	amount                       int64
}

// moneyFacts loads the refund or payment the edit waits for. ready is false while it has not settled.
func (s *Service) moneyFacts(ctx context.Context, tx *tenancy.Tx, m match, st money.EditStageSettlement, req money.EditRequirement, facts *money.EditActivationFacts) (ready bool, err error) {
	if st.RefundID != nil {
		r := &money.EditMoneyLink{ID: *st.RefundID}
		var currency *string
		err := tx.QueryRow(ctx, `SELECT r.state::text, r.order_id::text, r.amount, p.currency FROM refund r LEFT JOIN payment p ON p.id = r.payment_id AND p.store_id = r.store_id AND p.order_id = r.order_id
			WHERE r.store_id = $1 AND r.id = $2`, tx.StoreID(), *st.RefundID).Scan(&r.State, &r.OrderID, &r.Amount, &currency)
		if err != nil && !tenancy.NoRows(err) {
			return false, err
		}
		if err == nil {
			r.Currency, facts.Refund = value(currency), r
		}
	}
	var attempt *tenderRow
	if st.PaymentAttemptID != nil {
		var t tenderRow
		err := tx.QueryRow(ctx, "SELECT id::text, order_id::text, method, coalesce(account_id, ''), coalesce(mode, ''), currency, amount, provider_ref, payment_id::text FROM payment_attempt WHERE store_id = $1 AND id = $2",
			tx.StoreID(), *st.PaymentAttemptID).Scan(&t.id, &t.orderID, &t.method, &t.account, &t.mode, &t.currency, &t.amount, &t.providerRef, &t.paymentID)
		if err != nil && !tenancy.NoRows(err) {
			return false, err
		}
		if err == nil {
			attempt = &t
		}
	}
	paid, err := findPayment(ctx, tx, m, attempt)
	if err != nil {
		return false, err
	}
	if req.RequiredRefund > 0 && (facts.Refund == nil || facts.Refund.State != "Settled") || req.RequiredTender > 0 && (paid == nil || paid.state != "Settled") {
		return false, nil
	}
	if m.attemptID != "" && (attempt == nil || attempt.id != m.attemptID) {
		return false, differs("the payment belongs to another attempt")
	}
	if paid != nil {
		byAccount := attempt != nil && (attempt.method == "stripe" || sameText(paid.account, &attempt.account) && sameText(paid.mode, &attempt.mode))
		if attempt == nil || value(paid.currency) == "" || paid.orderID != attempt.orderID || *paid.currency != attempt.currency || paid.amount != attempt.amount || paid.method != attempt.method ||
			value(attempt.providerRef) != "" && !sameText(paid.ref, attempt.providerRef) || !byAccount {
			return false, differs("the payment is not the attempted one")
		}
		facts.Tender = &money.EditMoneyLink{ID: attempt.id, State: paid.state, OrderID: paid.orderID, Currency: *paid.currency, Amount: paid.amount}
	}
	if facts.Refund != nil && facts.Refund.Currency == "" {
		return false, differs("the refunded payment has no currency")
	}
	return true, nil
}

func findPayment(ctx context.Context, tx *tenancy.Tx, m match, attempt *tenderRow) (*paidRow, error) {
	where, args := "id = $2", []any{tx.StoreID()}
	switch {
	case m.paymentID != "":
		args = append(args, m.paymentID)
	case attempt != nil && attempt.paymentID != nil:
		args = append(args, *attempt.paymentID)
	case attempt != nil && value(attempt.providerRef) != "":
		where, args = "order_id = $2 AND state = 'Settled' AND method = $3 AND provider_ref = $4", append(args, m.orderID, attempt.method, *attempt.providerRef)
		if attempt.method != "stripe" { // a Stripe reference is unique by itself
			where, args = where+" AND gateway_account = $5 AND gateway_mode = $6", append(args, attempt.account, attempt.mode)
		}
	default:
		return nil, nil
	}
	var p paidRow
	err := tx.QueryRow(ctx, "SELECT state::text, order_id::text, method, currency, gateway_account, gateway_mode, provider_ref, amount FROM payment WHERE store_id = $1 AND "+where+" LIMIT 1", args...).
		Scan(&p.state, &p.orderID, &p.method, &p.currency, &p.account, &p.mode, &p.ref, &p.amount)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &p, err
}

// postedExactly compares the restorations that appeared with the ones planned.
func postedExactly(before, after *credit.Evidence, plan *money.EditFundingPlan) bool {
	if after == nil {
		return false
	}
	added := 0
	for _, h := range after.History {
		if slices.ContainsFunc(before.History, func(x money.CreditRestoration) bool { return x.ID == h.ID }) {
			continue
		}
		added++
		if !slices.ContainsFunc(plan.Postings, func(p money.EditFundingPosting) bool {
			return p.IdempotencyKey == h.IdempotencyKey && p.Amount == h.Amount && h.Delta == h.Amount && sameText(h.OrderLineID, &p.OrderLineID) && h.Quantity != nil && *h.Quantity == p.Quantity &&
				sameText(h.Allocation, &p.Allocation) && slices.Equal(h.OperationalAllocation[p.OrderLineID], p.Units)
		}) {
			return false
		}
	}
	return added == len(plan.Postings)
}

// alreadyLive proves that a repeated activation finds the edit it activated.
func (s *Service) alreadyLive(ctx context.Context, tx *tenancy.Tx, e *stagedEdit, a *activation, facts money.EditActivationFacts, evidence *credit.Evidence) error {
	if _, err := money.CheckEditActivation(e.proposal, facts); err != nil {
		return err
	}
	live := members(e.after)["activatedPricingSnapshot"]
	if isNull(live) || evidence == nil {
		return differs("the activation receipt has no pricing")
	}
	if err := sameEconomics(live, e.proposal.PricingSnapshot); err != nil {
		return err
	}
	replayed, err := s.Credit.PrepareEdit(ctx, tx, e.orderID, e.id, a.Targets, &money.CommittedEdit{RequestDigest: e.proposal.RequestDigest, PostingKeys: e.proposal.PostingKeys})
	if err != nil {
		return err
	}
	if replayed == nil || !replayed.Plan.Replay {
		return differs("the activation receipt has no funding")
	}
	var lines struct {
		Lines []struct {
			ID       string `json:"orderLineId"`
			Quantity int64  `json:"quantity"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(live, &lines); err != nil {
		return err
	}
	quantities := []money.LineQuantity{}
	for _, l := range lines.Lines {
		quantities = append(quantities, money.LineQuantity{ID: l.ID, Quantity: l.Quantity})
	}
	_, err = money.ReadCurrentOrderPricingSnapshot(live, money.CurrentPricingContext{SnapshotContext: money.SnapshotContext{Currency: e.proposal.Requirement.Currency, OrderLines: quantities, Mode: money.ModeSettlement},
		Evidence: &evidence.CreditEvidence, Sources: evidence.Sources})
	return err
}

// finish does what follows an activated edit: points, the paid transition or the entitlements, mail and history.
func (s *Service) finish(ctx context.Context, tx *tenancy.Tx, e *stagedEdit, a *activation, c *change) error {
	o := c.order
	due, err := orderstate.AmountDue(ctx, tx, o.ID, c.totals.GrandTotal)
	if err != nil {
		return err
	}
	if _, err := s.syncPoints(ctx, tx, c, e.id, a.TaxRate, a.TaxInclusive, due); err != nil {
		return err
	}
	final := o.State
	switch state := orderstate.State(o.State); {
	case due > 0:
	case state == orderstate.PendingPayment:
		paidAt := effects.Now()
		if _, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderPaidTransition, ID: o.ID, OrderID: o.ID, Mutations: []settlement.Mutation{settlement.PayOrder{OrderID: o.ID, PlacedAt: paidAt}},
			Effects: settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: o.ID, CustomerID: o.CustomerID, PaidAt: paidAt, Variant: settlement.Settle})}); err != nil {
			return err
		}
		final = string(orderstate.Paid)
	case state.InPaidLifecycle():
		if err := s.settleBalance(ctx, tx, o, e.id, a.Principal); err != nil {
			return err
		}
	}
	var before orderRow
	if err := json.Unmarshal(a.BeforeOrder, &before); err != nil {
		return err
	}
	if a.Notify && value(a.Recipient) != "" {
		// The mail looks as the store did when the edit was accepted, not as it does when the money arrives.
		if _, err := s.Mail.OrderUpdated(ctx, tx, UpdatedMail{To: *a.Recipient, Store: &loyalty.StoreFacts{Name: a.Store.Name, Currency: a.Store.Currency, Config: a.Store.Config}, Code: o.Code, Currency: o.Currency, AppKeys: appKeys(a.Variants), BeforeTotal: before.GrandTotal, AfterTotal: c.totals.GrandTotal,
			Changes: a.Changes, Balance: e.balance, Reason: a.Reason, OrderID: o.ID, DedupeKey: "order_updated:" + e.id}); err != nil {
			return err
		}
	}
	if err := audit(ctx, tx, a.Actor, o.ID, "edit", before.State, final, map[string]any{"editId": e.id, "proposalDigest": e.proposal.ProposalDigest, "previousGrandTotal": before.GrandTotal, "grandTotal": c.totals.GrandTotal,
		"balance": e.balance}); err != nil {
		return err
	}
	return events.Emit(ctx, tx, "order.updated", map[string]any{"code": o.Code, "editId": e.id, "previousGrandTotal": before.GrandTotal, "grandTotal": c.totals.GrandTotal, "balance": e.balance, "currency": o.Currency,
		"reason": a.Reason})
}

var _ payments.Edits = (*Service)(nil)
