package credit

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/storedrow"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Evidence is everything stored about the credit an order was paid with.
type Evidence struct {
	money.CreditEvidence
	Sources []money.PricingSource // the order's edits
	// LedgerDigest covers the whole redemption and restoration rows. A prepared edit takes effect only on the same ledger.
	LedgerDigest string

	redemption json.RawMessage   // stored rows
	history    []json.RawMessage // in the order of History
}

// ProofError is stored evidence that contradicts itself, as opposed to a database that could not be read.
type ProofError struct{ Err error }

func (e *ProofError) Error() string { return e.Err.Error() }
func (e *ProofError) Unwrap() error { return e.Err }

func proof(err error) error {
	if err == nil {
		return nil
	}
	return &ProofError{err}
}

// ReadFunding loads the redemption and every restoration, unfiltered, so that a malformed row fails the proof instead of
// being overlooked. nil means the order was not paid with credit.
func ReadFunding(ctx context.Context, tx *tenancy.Tx, orderID string) (*Evidence, error) {
	redeem, err := redemptionForOrder(ctx, tx, orderID)
	if err != nil || redeem == nil {
		return nil, err
	}
	rows, err := storedrow.Query(ctx, tx, "account_credit_transaction", "t.store_id = $1 AND (t.id = $2 OR t.order_id = $3 AND t.kind = 'RESTORE')", tx.StoreID(), redeem.ID, orderID)
	if err != nil {
		return nil, err
	}
	e := &Evidence{}
	e.HistoryComplete, e.History = true, []money.CreditRestoration{}
	e.history = []json.RawMessage{}
	for _, raw := range rows {
		var row money.CreditRestoration
		err := json.Unmarshal(raw, &row)
		var mistyped *json.UnmarshalTypeError
		if err != nil && !errors.As(err, &mistyped) { // a mistyped allocation stays empty and is refused by the proof
			return nil, err
		}
		if row.ID != redeem.ID {
			e.History = append(e.History, row)
			e.history = append(e.history, raw)
			continue
		}
		e.redemption = raw
		e.Redemption = money.CreditRedemption{ID: row.ID, OrderID: row.OrderID, AccountCreditID: row.AccountCreditID, Kind: row.Kind, Status: row.Status, Amount: row.Amount, Delta: row.Delta,
			OperationalAllocation: row.OperationalAllocation}
	}
	e.LedgerDigest, err = money.EditLedgerDigest(e.redemption, e.history)
	return e, err
}

type refundRow struct {
	ID       string          `json:"id"`
	State    string          `json:"state"`
	Metadata json.RawMessage `json:"metadata"`
	Amount   int64           `json:"amount"`
}

func readRefunds(ctx context.Context, tx *tenancy.Tx, orderID string) ([]money.CreditRefund, error) {
	rows, err := tx.Query(ctx, `SELECT r.id::text, r.state::text, coalesce(r.metadata, 'null'), r.amount,
		coalesce((SELECT jsonb_agg(jsonb_build_object('id', l.id, 'orderLineId', l.order_line_id, 'quantity', l.quantity, 'amount', l.amount)) FROM refund_line l WHERE l.store_id = r.store_id AND l.refund_id = r.id), '[]')
		FROM refund r WHERE r.store_id = $1 AND r.order_id = $2`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []money.CreditRefund{}
	for rows.Next() {
		var r refundRow
		var lines json.RawMessage
		if err := rows.Scan(&r.ID, &r.State, &r.Metadata, &r.Amount, &lines); err != nil {
			return nil, err
		}
		x := money.CreditRefund{ID: r.ID, State: r.State, Metadata: r.Metadata, Amount: &r.Amount, Lines: []money.CreditRefundLine{}}
		if !orderstate.IsEditRefund(r.Metadata) { // an edit refund's lines name units that are no longer billed
			if err := json.Unmarshal(lines, &x.Lines); err != nil {
				return nil, err
			}
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// PricingSources are the order's edits as current pricing follows them.
func PricingSources(ctx context.Context, tx *tenancy.Tx, orderID string) ([]money.PricingSource, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, order_id::text, before, after, coalesce(settlement, 'null') FROM order_edit WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []money.PricingSource{}
	for rows.Next() {
		var p money.PricingSource
		if err := rows.Scan(&p.ID, &p.OrderID, &p.Before, &p.After, &p.Settlement); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func pick(raw storedrow.Row, names ...string) (map[string]json.RawMessage, error) {
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, n := range names {
		out[n] = row[n]
	}
	return out, nil
}

func isNull(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

// ReadEvidence loads the ledger, the refunds and the edits that current pricing of a credited order rests on. For an
// imported order that carries no snapshot yet, ImportedOrigin is the placement proven from its source rows.
func ReadEvidence(ctx context.Context, tx *tenancy.Tx, orderID string) (*Evidence, error) {
	e, err := ReadFunding(ctx, tx, orderID)
	if err != nil || e == nil {
		return nil, err
	}
	accounts, err := storedrow.Query(ctx, tx, "account_credit", "t.store_id = $1 AND t.id = $2", tx.StoreID(), e.Redemption.AccountCreditID)
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, fail(Allocated, "Credit source account is missing")
	}
	account, err := pick(accounts[0], "id", "storeId", "promotionId", "currency", "sourceKey", "sourceId", "sourceRecord", "sourcePromotionRecord", "sourceDigest")
	if err != nil {
		return nil, err
	}
	var promotion json.RawMessage
	err = tx.QueryRow(ctx, `SELECT jsonb_build_object('id', p.id, 'storeId', p.store_id, 'type', p.type) FROM promotion p JOIN account_credit a ON a.promotion_id = p.id
		WHERE a.store_id = $1 AND a.id = $2 AND p.store_id = $1 AND p.type = 'account_credit'`, tx.StoreID(), e.Redemption.AccountCreditID).Scan(&promotion)
	if tenancy.NoRows(err) {
		return nil, fail(Allocated, "Credit source promotion linkage differs")
	}
	if err != nil {
		return nil, err
	}
	account["promotion"] = promotion
	if e.Refunds, err = readRefunds(ctx, tx, orderID); err != nil {
		return nil, err
	}
	e.RefundsComplete = true
	if e.Sources, err = PricingSources(ctx, tx, orderID); err != nil {
		return nil, err
	}
	redemptions, err := storedrow.Query(ctx, tx, "account_credit_transaction", "t.store_id = $1 AND t.id = $2", tx.StoreID(), e.Redemption.ID)
	if err != nil {
		return nil, err
	}
	redemption, err := pick(redemptions[0], "id", "storeId", "orderId", "accountCreditId", "kind", "status", "amount", "delta", "operationalAllocation", "sourceKey", "sourceId", "sourceRecord",
		"sourceDigest", "allocation", "sourceOrderId")
	if err != nil {
		return nil, err
	}
	if isNull(account["sourceKey"]) && isNull(account["sourceId"]) && isNull(redemption["sourceKey"]) && isNull(redemption["sourceId"]) {
		return e, nil
	}
	if e.ImportedSource, err = jsonx.Marshal(map[string]any{"accountSource": account, "redemptionSource": redemption}); err != nil {
		return nil, err
	}
	e.ImportedOrigin, err = importedOrigin(ctx, tx, orderID, e, account, redemption)
	return e, err
}

func importedOrigin(ctx context.Context, tx *tenancy.Tx, orderID string, e *Evidence, account, redemption map[string]json.RawMessage) (json.RawMessage, error) {
	in := money.ImportedOriginInput{StoreID: tx.StoreID(), OrderID: orderID, Evidence: e.CreditEvidence}
	var snapshot json.RawMessage
	t := &in.Totals
	err := tx.QueryRow(ctx, `SELECT currency, coalesce(metadata, 'null'), coupon_codes, pricing_snapshot, subtotal, discount_total, shipping_total, tax_total, grand_total FROM "order" WHERE store_id = $1 AND id = $2`,
		tx.StoreID(), orderID).Scan(&in.Currency, &in.Metadata, &in.CouponCodes, &snapshot, &t.Subtotal, &t.DiscountTotal, &t.ShippingTotal, &t.TaxTotal, &t.GrandTotal)
	if tenancy.NoRows(err) {
		return nil, fail(Allocated, "Imported credit order is missing")
	}
	if err != nil {
		return nil, err
	}
	if !isNull(snapshot) {
		if !money.IsImportedCreditOrigin(snapshot) {
			return nil, nil
		}
		_, err := money.CheckCreditOrigin(snapshot, &e.CreditEvidence)
		return snapshot, proof(err)
	}
	var loyalty struct {
		Loyalty struct {
			PointsDiscount json.RawMessage `json:"pointsDiscount"`
		} `json:"loyalty"`
	}
	_ = json.Unmarshal(in.Metadata, &loyalty)
	if points := loyalty.Loyalty.PointsDiscount; !isNull(points) {
		if json.Unmarshal(points, &t.PointsDiscount) != nil || t.PointsDiscount < 0 || t.PointsDiscount > money.MaxCents {
			return nil, fail(Allocated, "Imported credit loyalty money is invalid")
		}
	}
	if err := tx.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id', id, 'storeId', store_id, 'orderId', order_id, 'quantity', quantity - edit_removed_qty, 'unitPrice', unit_price,
		'lineSubtotal', line_subtotal, 'lineDiscount', line_discount, 'lineTax', line_tax, 'lineTotal', line_total, 'metadata', metadata)), '[]') FROM order_line WHERE store_id = $1 AND order_id = $2`,
		tx.StoreID(), orderID).Scan(&in.Lines); err != nil {
		return nil, err
	}
	if in.AccountSource, err = jsonx.Marshal(account); err != nil {
		return nil, err
	}
	if in.RedemptionSource, err = jsonx.Marshal(redemption); err != nil {
		return nil, err
	}
	pending, n := money.PendingImportedEdit{Redemption: e.redemption, History: e.history, Sources: e.Sources}, 0
	for _, s := range e.Sources {
		if orderstate.PendingEditStage(s.Settlement) {
			pending.ID, pending.OrderID, pending.Before, pending.After = s.ID, s.OrderID, s.Before, s.After
			n++
		}
	}
	if n == 0 {
		origin, err := money.BuildImportedCreditOrigin(in)
		return origin, proof(err)
	}
	if n > 1 {
		return nil, fail(Allocated, "Pending imported origin proof differs")
	}
	if err := tx.QueryRow(ctx, "SELECT fingerprint FROM order_edit WHERE store_id = $1 AND id = $2", tx.StoreID(), pending.ID).Scan(&pending.Fingerprint); err != nil {
		return nil, err
	}
	orders, err := storedrow.Query(ctx, tx, "order", "t.store_id = $1 AND t.id = $2", tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	pending.Order = orders[0]
	origin, err := money.ProvePendingImportedOrigin(in, pending)
	return origin, proof(err)
}
