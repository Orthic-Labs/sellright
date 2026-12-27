package orderedit

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// outcome is how an edit's balance was settled. It is stored as it is and answered as it is stored, whichever engine
// wrote it, so it stays a plain object.
type outcome map[string]any

// MarshalJSON writes the names in the order PostgreSQL keeps them, shortest first, so a fresh answer and a stored one
// read the same.
func (o outcome) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	names := slices.SortedFunc(maps.Keys(o), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	})
	var out jsval.Fields
	for _, name := range names {
		out.Add(name, o[name])
	}
	if out == nil {
		return []byte("{}"), nil
	}
	return jsonx.Marshal(out)
}

func (o outcome) text(name string) string { s, _ := o[name].(string); return s }

func (o outcome) ref(name string) *string {
	if s := o.text(name); s != "" {
		return &s
	}
	return nil
}

func (o outcome) with(more outcome) outcome {
	out := outcome{}
	for _, m := range []outcome{o, more} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func readOutcome(raw json.RawMessage) outcome {
	out := outcome{}
	_ = json.Unmarshal(raw, &out)
	return out
}

// Commit is an edit an admin accepted.
type Commit struct {
	StoreID, StoreSlug, Code, Actor string
	Principal                       settlement.ActorKind
	Ops                             []Op
	Options                         PricingOptions
	ExpectedGrandTotal              int64
	ExpectedBalance                 *int64
	AcceptanceHash                  *string // of the preview
	IdempotencyKey                  string
	Settlement                      *Settlement
	Notify                          bool
	Reason                          *string
}

func (in *Commit) fingerprint() (string, error) {
	var chosen any
	if in.Settlement != nil {
		chosen = in.Settlement.JSON
	}
	b, err := jsonx.Marshal(struct {
		Code     string          `json:"code"`
		Ops      json.RawMessage `json:"ops"`
		Chosen   any             `json:"settlement"`
		Total    int64           `json:"expectedGrandTotal"`
		Balance  *int64          `json:"expectedBalance"`
		Notify   bool            `json:"notify"`
		Reason   *string         `json:"reason"`
		Accepted *string         `json:"previewAcceptanceHash"`
		Options  PricingOptions  `json:"pricingOptions"`
	}{in.Code, opsJSON(in.Ops), chosen, in.ExpectedGrandTotal, in.ExpectedBalance, in.Notify, in.Reason, in.AcceptanceHash, in.Options})
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:]), err
}

// Result is the edited order and how its balance stands.
type Result struct {
	EditID             string  `json:"editId"`
	Code               string  `json:"code"`
	State              string  `json:"state"`
	GrandTotal         int64   `json:"grandTotal"`
	PreviousGrandTotal int64   `json:"previousGrandTotal"`
	Balance            int64   `json:"balance"`
	AmountDue          int64   `json:"amountDue"`
	Settlement         outcome `json:"settlement"`
	Replay             bool    `json:"replay"`
	EmailQueued        bool    `json:"emailQueued"`
}

type refundPlan struct {
	amount    int64
	paymentID string
	removed   []removedUnit
}

func feasible(state string, pays []refundable, amount int64, paymentID *string) (id, reason string) {
	if !orderstate.State(state).InPaidLifecycle() {
		return "", "only a paid order can be refunded; leave the credit instead"
	}
	pool := pays
	if paymentID != nil {
		pool = slices.DeleteFunc(slices.Clone(pays), func(r refundable) bool { return r.ID != *paymentID })
	}
	switch {
	case paymentID != nil && len(pool) == 0:
		return "", "the selected payment has nothing left to refund"
	case len(pool) == 0:
		return "", "no refundable payment on this order"
	case paymentID == nil && len(pool) > 1:
		return "", "select which payment to refund"
	case amount > pool[0].Available:
		return "", "the refund exceeds what is left on that payment"
	case amount == pool[0].Available:
		return "", "this would refund the whole payment — cancel or refund the order instead"
	}
	return pool[0].ID, ""
}

func (in *Commit) stale(p *plan) error {
	if in.Principal != settlement.Human && changesEntitlements(p.working.Lines, p.variants) {
		return refuse(http.StatusForbidden, "AGENT_FORBIDDEN", "agents cannot perform this action")
	}
	if !sameText(&p.acceptance, in.AcceptanceHash) || p.after.Totals.GrandTotal != in.ExpectedGrandTotal || in.ExpectedBalance != nil && *in.ExpectedBalance != p.balance.AmountDue {
		return conflict("PREVIEW_STALE", "the order changed since the preview — review the new totals and try again", "grandTotal", p.after.Totals.GrandTotal, "balance", p.balance.AmountDue)
	}
	return nil
}

func (s *Service) orderID(ctx context.Context, storeID, code string) (string, error) {
	id, found, err := locks.OrderIDByCode(ctx, s.DB, storeID, code)
	if err == nil && !found {
		err = refuse(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
	}
	return id, err
}

// locked runs fn under the locks a payment and a refund of the order take, so neither can start in between.
func (s *Service) locked(ctx context.Context, storeID, code, orderID string, fn func(context.Context) error) error {
	return s.DB.WithAdvisoryLocks(context.WithoutCancel(ctx), []string{"pay:" + storeID + ":" + code, refunds.LockKey(storeID, orderID)}, fn)
}

// Commit applies an edit once per idempotency key. The order, its stock and its records change in one transaction; a
// refund follows it, because the provider is never called with a transaction open. A refund that fails leaves the edit in
// place and is recorded on it.
func (s *Service) Commit(ctx context.Context, in Commit) (*Result, error) {
	fp, err := in.fingerprint()
	if err != nil {
		return nil, err
	}
	// Card payments prepared for the old amount are cancelled first, outside the locks their own webhook needs. Only an
	// edit that is new and would pass cancels anything.
	retire, known := false, false
	lookUp := func(ctx context.Context, tx *tenancy.Tx) (err error) {
		known, err = exists(ctx, tx, "SELECT 1 FROM order_edit WHERE store_id = $1 AND idempotency_key = $2", in.StoreID, in.IdempotencyKey)
		return err
	}
	err = s.DB.WithStore(ctx, in.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := lookUp(ctx, tx); err != nil || known {
			return err
		}
		p, err := planOrderEdit(ctx, tx, in.Code, in.Ops, in.Options, false)
		if err != nil {
			return err
		}
		retire = !inert(p.order, p.totals)
		return in.stale(p)
	})
	if errors.As(err, new(*Error)) {
		// The same request may have committed since the key was looked up. Then this one is a repeat, and gets that edit.
		if again := s.DB.WithStore(ctx, in.StoreID, lookUp); again != nil {
			return nil, again
		}
		if known {
			retire, err = false, nil
		}
	}
	if err != nil {
		return nil, err
	}
	orderID, err := s.orderID(ctx, in.StoreID, in.Code)
	if err != nil {
		return nil, err
	}
	if retire {
		if err := s.RetireIntents(ctx, in.StoreID, orderID, in.Actor); err != nil {
			return nil, err
		}
	}
	var out *Result
	err = s.locked(ctx, in.StoreID, in.Code, orderID, func(ctx context.Context) error {
		var refund *refundPlan
		err := s.Locker.WithLockedSet(ctx, in.StoreID, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
			out, refund, err = s.replay(ctx, tx, &in, fp)
			if err == nil && out == nil {
				out, refund, err = s.commit(ctx, tx, &in, fp)
			}
			return err
		})
		if err != nil {
			return busy(err)
		}
		if refund != nil {
			return s.refund(ctx, &in, orderID, refund, out)
		}
		return nil
	})
	return out, err
}

type editRow struct {
	id, orderID, fingerprint string
	key                      *string
	before, after            json.RawMessage
	settlement               json.RawMessage
	balance                  int64
	reason                   *string
}

const editColumns = "id::text, order_id::text, coalesce(fingerprint, ''), idempotency_key, before, after, coalesce(settlement, 'null'), balance, reason"

func (e *editRow) fields() []any {
	return []any{&e.id, &e.orderID, &e.fingerprint, &e.key, &e.before, &e.after, &e.settlement, &e.balance, &e.reason}
}

func loadEdit(ctx context.Context, tx *tenancy.Tx, where string, args ...any) (*editRow, error) {
	var e editRow
	err := tx.QueryRow(ctx, "SELECT "+editColumns+" FROM order_edit WHERE store_id = $1 AND "+where, append([]any{tx.StoreID()}, args...)...).Scan(e.fields()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &e, err
}

func removedOf(after json.RawMessage) []removedUnit {
	return value(decode[[]removedUnit](members(after)["removedUnits"]))
}

// replay answers a key that was used before from its stored edit. It also finishes what the first call could not.
func (s *Service) replay(ctx context.Context, tx *tenancy.Tx, in *Commit, fp string) (*Result, *refundPlan, error) {
	prior, err := loadEdit(ctx, tx, "idempotency_key = $2", in.IdempotencyKey)
	if err != nil || prior == nil {
		return nil, nil, err
	}
	o, err := loadOrder(ctx, tx, "t.id", prior.orderID, false)
	if err != nil {
		return nil, nil, err
	}
	if o == nil || o.Code != in.Code || prior.fingerprint != fp {
		return nil, nil, conflict("IDEMPOTENCY_KEY_REUSED", "this idempotency key was used for a different edit")
	}
	if orderstate.ReconciliationRequired(o.Metadata) {
		return nil, nil, unreconciled()
	}
	st := outcome{"type": "none", "status": "none"}
	if !isNull(prior.settlement) {
		if st, err = liveOutcome(ctx, tx, readOutcome(prior.settlement)); err != nil {
			return nil, nil, err
		}
	}
	if orderstate.PendingEditStage(prior.settlement) {
		if _, err := s.activate(ctx, tx, match{orderID: o.ID, refundID: st.text("refundId"), attemptID: st.text("paymentAttemptId")}); err != nil {
			return nil, nil, err
		}
		if prior, err = loadEdit(ctx, tx, "id = $2", prior.id); err != nil {
			return nil, nil, err
		}
		st = readOutcome(prior.settlement)
		if o, err = loadOrder(ctx, tx, "t.id", prior.orderID, false); err != nil {
			return nil, nil, err
		}
	}
	due, err := orderstate.AmountDue(ctx, tx, o.ID, o.GrandTotal)
	if err != nil {
		return nil, nil, err
	}
	var before struct {
		Totals totalsView `json:"totals"`
	}
	if err := json.Unmarshal(prior.before, &before); err != nil {
		return nil, nil, err
	}
	out := &Result{EditID: prior.id, Code: o.Code, State: o.State, GrandTotal: o.GrandTotal, PreviousGrandTotal: before.Totals.GrandTotal, Balance: prior.balance, AmountDue: due, Settlement: st, Replay: true}
	if status := st.text("status"); st.text("type") == refundNow && status != "settled" && status != "reconciliation_required" && prior.balance < 0 && st.ref("paymentId") != nil {
		if retried, err := prior.retried(ctx, tx); err != nil || retried {
			return out, nil, err // a later attempt decides: the first refund must not be read, or asked for, again
		}
		if paid, err := exists(ctx, tx, "SELECT 1 FROM payment WHERE id = $1", st.text("paymentId")); err != nil {
			return nil, nil, err
		} else if paid {
			return out, &refundPlan{-prior.balance, st.text("paymentId"), removedOf(prior.after)}, nil
		}
	}
	return out, nil, nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return strings.Join([]string{h[:8], h[8:12], h[12:16], h[16:20], h[20:]}, "-")
}

func newToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (s *Service) commit(ctx context.Context, tx *tenancy.Tx, in *Commit, fp string) (*Result, *refundPlan, error) {
	pl, err := runPlan(ctx, tx, in.Code, in.Ops, in.Options, true)
	if err != nil {
		return nil, nil, err
	}
	p := pl.plan
	if err := in.stale(p); err != nil {
		return nil, nil, err
	}
	balance := p.balance.AmountDue
	chosen, err := validateSettlement(balance, in.Settlement)
	if err != nil {
		return nil, nil, err
	}
	kind := "none"
	if chosen != nil {
		kind = chosen.Type
	}
	var refund *refundPlan
	if kind == refundNow {
		id, reason := feasible(p.order.State, p.refundable, -balance, chosen.PaymentID)
		if reason != "" {
			return nil, nil, conflict("REFUND_NOT_POSSIBLE", reason, "reason", reason)
		}
		refund = &refundPlan{-balance, id, p.removed}
	}
	if kind == sendPayLink && p.recipient == nil {
		return nil, nil, conflict("NO_RECIPIENT", "this order has no customer email to send a pay link to")
	}
	if p.credit != nil {
		out, err := s.prepare(ctx, tx, in, pl, chosen, kind, fp, refund)
		return out, refund, err
	}
	out, err := s.applyNow(ctx, tx, in, p, chosen, kind, fp, refund)
	return out, refund, err
}

func (p *plan) policyOrder(storeID string, total int64) policy.Order {
	o := p.order
	return policy.Order{ID: o.ID, StoreID: storeID, Code: o.Code, State: orderstate.State(o.State), Currency: o.Currency, GrandTotal: total, CustomerID: o.CustomerID, Metadata: o.Metadata}
}

// mayRecord asks the store's payment policies about money an admin says arrived.
func (s *Service) mayRecord(ctx context.Context, tx *tenancy.Tx, order policy.Order, unavailable string) error {
	err := s.Policies.CheckPlacement(ctx, tx, policy.Manual, order)
	var veto *policy.VetoError
	var down *policy.UnavailableError
	switch {
	case errors.As(err, &veto):
		e := &Error{Status: http.StatusConflict, Code: veto.Veto.Code, Message: veto.Veto.Message}
		if veto.Veto.State != nil {
			e.Extra = jsval.Fields{{Key: "state", Value: *veto.Veto.State}}
		}
		return e
	case errors.As(err, &down):
		return refuse(http.StatusServiceUnavailable, "PAYMENT_POLICY_UNAVAILABLE", unavailable)
	}
	return err
}

func (s *Service) published(tx *tenancy.Tx, slug string) {
	tx.AfterCommit(func() { s.StockChanged(slug) })
}

func appKeys(vs []*Variant) (out []*string) {
	for _, v := range vs {
		out = append(out, v.AppKey)
	}
	return out
}

func (s *Service) applyNow(ctx context.Context, tx *tenancy.Tx, in *Commit, p *plan, chosen *Settlement, kind, fp string, refund *refundPlan) (*Result, error) {
	o, balance := p.order, p.balance.AmountDue
	released, err := s.releaseStock(ctx, tx, p.deltas)
	if err != nil {
		return nil, err
	}
	backorder, reserved, err := reserveStock(ctx, tx, p.deltas, p.variants, "insufficient stock for the added quantity")
	if err != nil {
		return nil, err
	}
	if released || reserved {
		s.published(tx, in.StoreSlug)
	}
	c := &change{order: o, working: p.working, perLine: p.perLine, lineIDs: map[string]string{}, variants: p.variants, backorder: backorder, totals: p.totals, shipping: p.shipping, isPreOrder: p.isPreOrder,
		receipt: o.ReceiptToken, actor: in.Actor}
	for _, l := range p.working.Lines {
		c.lineIDs[l.Key] = or(l.ID, "")
		if l.ID == nil {
			c.lineIDs[l.Key] = newID()
		}
	}
	for _, a := range p.stack.Result.Applied {
		if !slices.Contains(c.applied, a.PromotionID) {
			c.applied = append(c.applied, a.PromotionID)
		}
	}
	if p.promotion != nil {
		c.promotionID = &p.promotion.id
	}
	priced, err := money.BuildOrderPricingSnapshot(p.stack.Input, p.stack.Result, c.lineIDs)
	if err != nil {
		return nil, err
	}
	c.pricing = priced.JSON
	if kind == sendPayLink && c.receipt == nil {
		token := newToken()
		c.receipt = &token
	}
	if err := c.write(ctx, tx); err != nil {
		return nil, err
	}

	st := outcome{"type": kind, "status": "none"}
	editID, err := s.record(ctx, tx, in, p, c, fp, st)
	if err != nil {
		return nil, err
	}
	switch kind {
	case recordPayment:
		if err := s.recordTender(ctx, tx, in, p, chosen, editID, st); err != nil {
			return nil, err
		}
	case sendPayLink:
		st["status"] = "sent"
	case leaveDue:
		st["status"] = "due"
	case leaveCredit:
		st["status"] = "credit"
	case refundNow:
		st["status"], st["paymentId"], st["amount"] = "pending", refund.paymentID, refund.amount
	}
	due, err := orderstate.AmountDue(ctx, tx, o.ID, p.totals.GrandTotal)
	if err != nil {
		return nil, err
	}
	earned, err := s.syncPoints(ctx, tx, c, editID, p.taxRate, p.taxInclusive, due)
	if err != nil {
		return nil, err
	}
	out := &Result{EditID: editID, Code: o.Code, GrandTotal: p.totals.GrandTotal, PreviousGrandTotal: o.GrandTotal, Balance: balance, AmountDue: due, Settlement: st}
	changes, link := p.describe(), ""
	if kind == sendPayLink {
		link = *c.receipt
	}
	if p.recipient != nil && in.Notify {
		out.EmailQueued, err = s.Mail.OrderUpdated(ctx, tx, UpdatedMail{To: *p.recipient, Code: o.Code, Currency: o.Currency, AppKeys: appKeys(p.variantList), BeforeTotal: o.GrandTotal, AfterTotal: p.totals.GrandTotal,
			Changes: changes, Balance: balance, PayToken: link, Reason: in.Reason, OrderID: o.ID, DedupeKey: "order_updated:" + editID})
	} else if p.recipient != nil && link != "" {
		out.EmailQueued, err = s.Mail.BalanceDue(ctx, tx, BalanceDueMail{To: *p.recipient, Code: o.Code, Currency: o.Currency, AppKeys: appKeys(p.variantList), AmountDue: balance, PayToken: link,
			DedupeKey: "order_balance_due:" + editID})
	}
	if err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT state::text FROM "order" WHERE store_id = $1 AND id = $2`, tx.StoreID(), o.ID).Scan(&out.State); err != nil {
		return nil, err
	}
	if err := storeOutcome(ctx, tx, editID, st); err != nil {
		return nil, err
	}
	data := map[string]any{"editId": editID, "reason": in.Reason, "changes": changes, "previousGrandTotal": o.GrandTotal, "grandTotal": p.totals.GrandTotal, "balance": balance, "settlement": kind, "notifyCustomer": in.Notify}
	if earned != nil && earned.Delta != 0 {
		data["loyaltyEarn"] = earned
	}
	if err := audit(ctx, tx, in.Actor, o.ID, "edit", o.State, out.State, data); err != nil {
		return nil, err
	}
	if err := events.Emit(ctx, tx, "order.updated", map[string]any{"code": o.Code, "editId": editID, "previousGrandTotal": o.GrandTotal, "grandTotal": p.totals.GrandTotal, "balance": balance, "currency": o.Currency,
		"reason": in.Reason}); err != nil {
		return nil, err
	}
	// Entitlements follow the money: when nothing is owed no later payment would settle them.
	if orderstate.State(out.State).InPaidLifecycle() && due <= 0 {
		err = s.settleBalance(ctx, tx, o, editID, in.Principal)
	}
	return out, err
}

func (s *Service) settleBalance(ctx context.Context, tx *tenancy.Tx, o *orderRow, editID string, actor settlement.ActorKind) error {
	_, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderEditBalanceSettled, ID: editID, Mutations: []settlement.Mutation{},
		Effects: settlement.EditBalanceEffects(o.ID, o.CustomerID, false, actor, effects.Now())})
	return err
}

// record writes the edit's row: what the order was, what it is and the prices of both, so that the next edit can prove
// them.
func (s *Service) record(ctx context.Context, tx *tenancy.Tx, in *Commit, p *plan, c *change, fp string, st outcome) (string, error) {
	before := map[string]any{"financialLines": rowsOf(p.lines, false)}
	if !isNull(p.order.PricingSnapshot) {
		before["currentPricing"] = p.order.PricingSnapshot
	} else if p.legacy != nil {
		before["currentPricing"] = p.legacy.JSON
	}
	if p.importedBasis != nil {
		before["importedPricingBasis"], before["storedOrder"] = p.importedBasis, p.order.row
	}
	after := p.after
	after.Lines = slices.Clone(after.Lines)
	for i, l := range p.working.Lines {
		id := c.lineIDs[l.Key]
		after.Lines[i].ID = &id
	}
	digest, err := money.CreditPricingSnapshotDigest(c.pricing)
	if err != nil {
		return "", err
	}
	b, err := merged(p.before, before)
	if err != nil {
		return "", err
	}
	a, err := merged(after, map[string]any{"removedUnits": p.removed, "pricingOptions": p.options, "currentPricing": c.pricing, "currentPricingDigest": digest})
	if err != nil {
		return "", err
	}
	id := newID()
	return id, insertEdit(ctx, tx, in, id, p.order.ID, fp, b, a, p.balance.AmountDue, st)
}

func merged(view orderView, more map[string]any) (json.RawMessage, error) {
	b, err := jsonx.Marshal(view)
	if err != nil {
		return nil, err
	}
	m := members(b)
	for k, v := range more {
		if m[k], err = jsonx.Marshal(v); err != nil {
			return nil, err
		}
	}
	return jsonx.Marshal(m)
}

func insertEdit(ctx context.Context, tx *tenancy.Tx, in *Commit, id, orderID, fp string, before, after json.RawMessage, balance int64, st outcome) error {
	b, err := jsonx.Marshal(st)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO order_edit (id, store_id, order_id, idempotency_key, fingerprint, before, after, balance, settlement, reason, actor)
		VALUES ($1, $2, $3, $4, $5, $6::text::jsonb, $7::text::jsonb, $8, $9::text::jsonb, $10, $11)`,
		id, tx.StoreID(), orderID, in.IdempotencyKey, fp, string(before), string(after), balance, string(b), in.Reason, in.Actor)
	return err
}

func storeOutcome(ctx context.Context, tx *tenancy.Tx, editID string, st outcome) error {
	b, err := jsonx.Marshal(st)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE order_edit SET settlement = $3::text::jsonb WHERE store_id = $1 AND id = $2", tx.StoreID(), editID, string(b))
	return err
}

func (in *Commit) manualFacts(chosen *Settlement, editID string) map[string]any {
	return map[string]any{"method": chosen.Method, "reference": chosen.Reference, "recordedBy": in.Actor, "editId": editID}
}

func (s *Service) recordTender(ctx context.Context, tx *tenancy.Tx, in *Commit, p *plan, chosen *Settlement, editID string, st outcome) error {
	o := p.order
	paid := or(chosen.Amount, p.balance.AmountDue)
	if err := s.mayRecord(ctx, tx, p.policyOrder(in.StoreID, p.totals.GrandTotal), "payment is temporarily unavailable, retry shortly"); err != nil {
		return err
	}
	metadata, err := jsonx.Marshal(map[string]any{"manual": in.manualFacts(chosen, editID)})
	if err != nil {
		return err
	}
	ref := "manual:" + editID
	applied, err := s.Settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.ID, Method: "manual", Amount: &paid, EditID: editID,
		Result: gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref, Metadata: metadata}})
	if err != nil {
		return err
	}
	var id *string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM payment WHERE order_id = $1 AND provider_ref = $2", o.ID, ref).Scan(&id); err != nil && !tenancy.NoRows(err) {
		return err
	}
	st["status"], st["amount"], st["paymentMethod"], st["reference"] = "recorded", paid, chosen.Method, chosen.Reference
	if id != nil {
		st["paymentId"] = *id
	}
	return audit(ctx, tx, in.Actor, o.ID, "record_payment", o.State, string(applied.Order), map[string]any{"editId": editID, "method": chosen.Method, "reference": chosen.Reference, "amount": paid})
}

const (
	declined      = "the gateway declined the refund — retry it from the order edit, or leave it as credit"
	declinedAgain = "the gateway declined the refund again — retry later or leave it as credit"
)

// editLines attributes a refund to the units the edit removed, in line order, up to the refund itself. What is left is
// an adjustment. The same edit always gives the same lines, so a repeated request is the same refund.
func editLines(removed []removedUnit, amount int64) []refunds.EditLine {
	removed = slices.Clone(removed)
	slices.SortFunc(removed, func(a, b removedUnit) int { return strings.Compare(a.OrderLineID, b.OrderLineID) })
	var out []refunds.EditLine
	left := max(0, amount)
	for _, u := range removed {
		if u.Quantity > 0 {
			part := min(u.Amount, left)
			left -= part
			out = append(out, refunds.EditLine{OrderLineID: u.OrderLineID, Quantity: u.Quantity, Amount: part})
		}
	}
	return out
}

// request asks for the refund and returns what became of it. It never fails: the edit is in place already.
func (s *Service) request(ctx context.Context, storeID string, in refunds.Request, st outcome, failedMessage string) (outcome, error) {
	view, err := s.Refunds.RefundLocked(ctx, storeID, in)
	if err != nil {
		st = st.with(outcome{"status": "failed", "message": "refund could not be issued"})
		if e := new(refunds.Error); errors.As(err, &e) {
			st["message"] = e.Message
		} else {
			s.Log.Error("order edit refund failed", "err", err)
		}
		// The refund may exist although the answer was lost. It is linked, so that it stays visible.
		return s.recoverRefund(ctx, storeID, in.IdempotencyKey, st)
	}
	st = st.with(outcome{"refundId": view.RefundID, "refundState": string(view.RefundState), "status": "failed"})
	delete(st, "message")
	switch view.RefundState {
	case gateway.Settled:
		st["status"] = "settled"
	case gateway.Pending:
		st["status"] = "pending"
	case gateway.Failed:
		st["message"] = failedMessage
	}
	return st, nil
}

func (s *Service) recoverRefund(ctx context.Context, storeID, key string, st outcome) (outcome, error) {
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		err := tx.QueryRow(ctx, "SELECT r.id::text FROM refund r JOIN payment_attempt a ON a.id = r.attempt_id WHERE r.store_id = $1 AND a.idempotency_key = $2 LIMIT 1", storeID, "refund:"+key).Scan(&id)
		if tenancy.NoRows(err) {
			return nil
		}
		if err == nil {
			st, err = liveOutcome(ctx, tx, st.with(outcome{"refundId": id}))
		}
		return err
	})
	return st, err
}

// settle stores what a refund came to. A prepared edit may have been activated by the provider's callback meanwhile; what
// that wrote stands.
func (s *Service) settle(ctx context.Context, storeID, orderID, editID, actor, action string, st outcome) (out outcome, o *orderRow, due int64, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		edit, err := loadEdit(ctx, tx, "id = $2 FOR UPDATE", editID)
		if err != nil {
			return err
		}
		out = st
		retried := false
		if action == "edit_refund" {
			if retried, err = edit.retried(ctx, tx); err != nil {
				return err
			}
		}
		if retried {
			out = readOutcome(edit.settlement)
		} else if staged := readOutcome(edit.settlement); staged.text("phase") != "" {
			out = st.with(staged)
			if st.ref("refundId") != nil {
				out["refundId"], out["refundState"] = st["refundId"], st["refundState"]
			}
			if staged.text("phase") != money.EditActivated && staged.text("status") != "reconciliation_required" {
				out["status"], out["message"] = st["status"], st["message"]
				if out["message"] == nil {
					delete(out, "message")
				}
			}
		}
		if err := storeOutcome(ctx, tx, editID, out); err != nil {
			return err
		}
		if err := audit(ctx, tx, actor, orderID, action, "", "", outcome{"editId": editID}.with(out)); err != nil {
			return err
		}
		if o, err = loadOrder(ctx, tx, "t.id", orderID, false); err != nil {
			return err
		}
		due, err = orderstate.AmountDue(ctx, tx, orderID, o.GrandTotal)
		return err
	})
	return out, o, due, err
}

func (s *Service) refund(ctx context.Context, in *Commit, orderID string, r *refundPlan, out *Result) error {
	reason := orderstate.EditRefundReason(value(in.Reason))
	req := refunds.Request{OrderID: orderID, Actor: in.Actor, IdempotencyKey: "order-edit:" + in.IdempotencyKey, PaymentID: r.paymentID, Amount: &r.amount, Reason: &reason, OrderEdit: true,
		EditLines: editLines(r.removed, r.amount)}
	if out.Settlement.text("phase") != "" {
		req.EditID = out.EditID
	}
	st, err := s.request(ctx, in.StoreID, req, out.Settlement.with(outcome{"type": refundNow, "paymentId": r.paymentID, "amount": r.amount}), declined)
	if err != nil {
		return err
	}
	st, o, due, err := s.settle(ctx, in.StoreID, orderID, out.EditID, in.Actor, "edit_refund", st)
	if err != nil {
		return err
	}
	out.Settlement, out.State, out.GrandTotal, out.AmountDue = st, o.State, o.GrandTotal, due
	return nil
}

// liveOutcome replaces what an edit recorded of its refund by where the refund stands now: it settles or fails without
// the edit being told.
func liveOutcome(ctx context.Context, tx *tenancy.Tx, st outcome) (outcome, error) {
	if st.text("type") != refundNow || st.ref("refundId") == nil {
		return st, nil
	}
	var state string
	err := tx.QueryRow(ctx, "SELECT state::text FROM refund WHERE store_id = $1 AND id = $2", tx.StoreID(), st.text("refundId")).Scan(&state)
	if tenancy.NoRows(err) {
		return st, nil
	}
	return refundState(st, state), err
}

func refundState(st outcome, state string) outcome {
	if st.text("phase") != "" && st.text("status") == "reconciliation_required" {
		return st.with(outcome{"refundState": state})
	}
	status := "pending"
	switch gateway.State(state) {
	case gateway.Settled:
		status = "settled"
	case gateway.Failed:
		status = "failed"
	}
	if status == st.text("status") && state == st.text("refundState") {
		return st
	}
	out := st.with(outcome{"refundState": state, "status": status})
	delete(out, "message")
	if status == "failed" {
		out["message"] = declined
	}
	return out
}
