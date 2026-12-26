package refunds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The handlers serve the refund and return routes of the admin API. They expect the admin middleware in front of them.
// Input is checked before the permission, as the source does.

// Answer maps the refusals of this package to the admin API's envelope. Other errors pass through.
func Answer(err error) error {
	var known *Error
	var unreconciled *reservation.ReconciliationRequiredError
	switch {
	case errors.As(err, &known):
		return httpx.NewError(known.Status, "", known.Message)
	case errors.As(err, &unreconciled):
		return httpx.NewError(http.StatusConflict, reservation.ReconciliationRequiredCode, err.Error())
	}
	return err
}

func (s *Service) staff(r *http.Request, write, refunds bool) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err == nil && write {
		err = auth.RequireWrite(st)
	}
	if err == nil && refunds {
		err = auth.RequirePermission(st, "refunds")
	}
	return admin, st, err
}

func pathID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !input.UUID.MatchString(id) {
		return "", input.Invalid("id")
	}
	return id, nil
}

// RefundOrder is POST /v1/admin/orders/{code}/refund.
func (s *Service) RefundOrder(w http.ResponseWriter, r *http.Request) error {
	body, err := input.Body(r)
	if err != nil {
		return err
	}
	var in Request
	if v := body.Text("idempotencyKey", true, 1, 200, nil); v != nil {
		in.IdempotencyKey = *v
	}
	if v := body.Text("paymentId", false, 0, 0, input.UUID); v != nil {
		in.PaymentID = *v
	}
	in.Amount = body.Integer("amount", false, -jsnum.MaxSafeInteger)
	type sent struct {
		Line
		restock *bool
	}
	var lines []sent
	listed := body.List("lines", false, 0, func(o *input.Object) {
		var l sent
		if v := o.Text("orderLineId", true, 0, 0, input.UUID); v != nil {
			l.OrderLineID = *v
		}
		if v := o.Integer("quantity", true, 1); v != nil {
			l.Quantity = *v
		}
		l.restock = o.Flag("restock")
		lines = append(lines, l)
	})
	if v := body.Flag("restock"); v != nil {
		in.Restock = *v
	}
	in.ShippingAmount = body.Integer("shippingAmount", false, -jsnum.MaxSafeInteger)
	if v := body.Flag("creditMerchandiseReturn"); v != nil {
		in.CreditMerchandiseReturn = *v
	}
	in.Reason = body.Text("reason", false, 0, 0, nil)
	if err := body.Err(); err != nil {
		return err
	}
	if listed {
		for _, l := range lines { // a line's own choice wins over the request's
			l.Line.Restock = in.Restock
			if l.restock != nil {
				l.Line.Restock = *l.restock
			}
			in.Lines = append(in.Lines, l.Line)
		}
	}
	admin, st, err := s.staff(r, true, true)
	if err != nil {
		return err
	}
	in.Actor, in.TestPaymentsOnly = admin.Email, admin.Kind != auth.KindHuman
	code := r.PathValue("code")
	id, found, err := locks.OrderIDByCode(r.Context(), s.DB, st.StoreID, code)
	if err != nil {
		return err
	}
	if !found {
		return httpx.NewError(http.StatusNotFound, "", "Order not found")
	}
	in.OrderID = id
	v, err := s.Refund(r.Context(), st.StoreID, in)
	if err != nil {
		return Answer(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Code string `json:"code"`
		*View
	}{code, v})
}

// ApproveReturn is POST /v1/admin/returns/{id}/approve. The refund is named by the return, so approving twice refunds once.
func (s *Service) ApproveReturn(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	body, err := input.Body(r)
	if err != nil {
		return err
	}
	in := Request{IdempotencyKey: "return:" + id, ReturnID: id}
	if v := body.Text("paymentId", false, 0, 0, input.UUID); v != nil {
		in.PaymentID = *v
	}
	restock := body.Flag("restock")
	if v := body.Flag("creditMerchandiseReturn"); v != nil {
		in.CreditMerchandiseReturn = *v
	}
	if err := body.Err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true, true)
	if err != nil {
		return err
	}
	in.Actor = admin.Email
	var status string
	var refundID *string
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT order_id::text, status::text, refund_id::text FROM return_request WHERE id = $1 AND store_id = $2", id, st.StoreID).Scan(&in.OrderID, &status, &refundID)
	})
	if tenancy.NoRows(err) {
		return httpx.NewError(http.StatusNotFound, "", "Return not found")
	}
	if err != nil {
		return err
	}
	if restock != nil && openReturn(status) && refundID == nil { // the choice made now overrides every line of the request
		err := s.Locker.WithLockedSet(r.Context(), st.StoreID, orderSubject(in.OrderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			o, err := lockOrder(ctx, tx, in.OrderID)
			if err != nil {
				return err
			}
			if o == nil {
				return refuse(http.StatusNotFound, "Order not found")
			}
			if orderstate.ReconciliationRequired(o.metadata) {
				return &reservation.ReconciliationRequiredError{}
			}
			_, err = tx.Exec(ctx, "UPDATE return_line SET restock = $3 WHERE return_id = $1 AND store_id = $2", id, tx.StoreID(), *restock)
			return err
		})
		if err != nil {
			return Answer(err)
		}
	}
	v, err := s.Refund(r.Context(), st.StoreID, in)
	if err != nil {
		return Answer(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		ID string `json:"id"`
		*View
	}{id, v})
}

type createdID struct {
	ID string `json:"id"`
}

// OpenReturn is POST /v1/admin/orders/{code}/returns.
func (s *Service) OpenReturn(w http.ResponseWriter, r *http.Request) error {
	body, err := input.Body(r)
	if err != nil {
		return err
	}
	var lines []Line
	body.List("lines", true, 1, func(o *input.Object) {
		l := Line{Restock: true}
		if v := o.Text("orderLineId", true, 0, 0, nil); v != nil {
			l.OrderLineID = *v
		}
		if v := o.Integer("quantity", true, 1); v != nil {
			l.Quantity = *v
		}
		if v := o.Flag("restock"); v != nil {
			l.Restock = *v
		}
		lines = append(lines, l)
	})
	reason := body.Text("reason", false, 0, 0, nil)
	if err := body.Err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true, false)
	if err != nil {
		return err
	}
	code := r.PathValue("code")
	out := createdID{}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		var orderID string
		err := tx.QueryRow(ctx, `SELECT id::text FROM "order" WHERE code = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, code, tx.StoreID()).Scan(&orderID)
		if tenancy.NoRows(err) {
			return httpx.NewError(http.StatusNotFound, "", "order not found")
		}
		if err != nil {
			return err
		}
		sold, err := orderLines(ctx, tx, orderID, false)
		if err != nil {
			return err
		}
		for _, l := range lines {
			if row := findLine(sold, l.OrderLineID); row == nil || l.Quantity > row.quantity-row.refunded {
				return httpx.NewError(http.StatusConflict, "", "return quantity exceeds the unrefunded quantity on a line")
			}
		}
		if err := tx.QueryRow(ctx, "INSERT INTO return_request (store_id, order_id, reason, status) VALUES ($1, $2, $3, 'requested') RETURNING id::text", tx.StoreID(), orderID, reason).Scan(&out.ID); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.Exec(ctx, "INSERT INTO return_line (store_id, return_id, order_line_id, quantity, restock) VALUES ($1, $2, $3, $4, $5)",
				tx.StoreID(), out.ID, l.OrderLineID, l.Quantity, l.Restock); err != nil {
				return err
			}
		}
		return effects.Audit(ctx, tx, admin.Email, "return", out.ID, "create", map[string]any{"orderCode": code, "lines": len(lines)})
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// RejectReturn is POST /v1/admin/returns/{id}/reject. The customer is told, with the reason staff give; {"notify": false}
// declines without a word. A request without a body is one from before either existed.
func (s *Service) RejectReturn(w http.ResponseWriter, r *http.Request) error {
	body, err := optionalBody(r)
	if err != nil {
		return err
	}
	var data map[string]any
	reason, notify := "", true
	if v := body.Text("reason", false, 0, 1000, nil); v != nil && strings.TrimSpace(*v) != "" {
		reason = strings.TrimSpace(*v)
		data = map[string]any{"reason": reason}
	}
	if v := body.Flag("notify"); v != nil {
		notify = *v
	}
	if err := body.Err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true, false)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		var status string
		var refundID *string
		err := tx.QueryRow(ctx, "SELECT status::text, refund_id::text FROM return_request WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE", id, tx.StoreID()).Scan(&status, &refundID)
		if tenancy.NoRows(err) {
			return httpx.NewError(http.StatusNotFound, "", "return not found")
		}
		if err != nil {
			return err
		}
		if refundID != nil || status != "requested" && status != "approved" {
			return httpx.NewError(http.StatusConflict, "", "Return already has a refund or is resolved")
		}
		if _, err := tx.Exec(ctx, "UPDATE return_request SET status = 'rejected', updated_at = $3 WHERE id = $1 AND store_id = $2", id, tx.StoreID(), effects.Now()); err != nil {
			return err
		}
		if data != nil {
			err = effects.Audit(ctx, tx, admin.Email, "return", id, "reject", data)
		} else {
			_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action) VALUES ($1, $2, 'return', $3, 'reject')", tx.StoreID(), admin.Email, id)
		}
		if err != nil || !notify {
			return err
		}
		return s.Mail.SendReturnDeclined(ctx, tx, id, reason)
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, createdID{id})
}

// optionalBody reads a body that may be missing or blank.
func optionalBody(r *http.Request) (*input.Object, error) {
	if r.Body != nil {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			raw = []byte("{}")
			r.Header.Set("Content-Type", "application/json")
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
	}
	return input.Body(r)
}

type returnRow struct {
	ID           string  `json:"id"`
	Status       string  `json:"status"`
	Reason       *string `json:"reason"`
	OrderCode    string  `json:"orderCode"`
	CreatedAt    string  `json:"createdAt"`
	RefundAmount *int64  `json:"refundAmount"`

	orderID string
}

const isoTime = "2006-01-02T15:04:05.000Z"

// ListReturns is GET /v1/admin/returns.
func (s *Service) ListReturns(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var status *string
	if q.Has("status") {
		v := q.Get("status")
		if !slices.Contains([]string{"requested", "approved", "rejected", "received", "refunded"}, v) {
			return input.Invalid("status")
		}
		status = &v
	}
	page, err := input.Query(q, "page", 1, 1, 0)
	if err != nil {
		return err
	}
	size, err := input.Query(q, "pageSize", 25, 1, 100)
	if err != nil {
		return err
	}
	_, st, err := s.staff(r, false, false)
	if err != nil {
		return err
	}
	out := struct {
		Items    []returnRow `json:"items"`
		Total    int64       `json:"total"`
		Page     int64       `json:"page"`
		PageSize int64       `json:"pageSize"`
	}{Items: []returnRow{}, Page: page, PageSize: size}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT r.id::text, r.order_id::text, r.status::text, r.reason, o.code, r.created_at FROM return_request r JOIN "order" o ON o.id = r.order_id
			WHERE r.store_id = $1 AND ($2::text IS NULL OR r.status::text = $2) ORDER BY r.created_at DESC LIMIT $3 OFFSET $4`, tx.StoreID(), status, size, (page-1)*size)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x returnRow
			var at time.Time
			if err := rows.Scan(&x.ID, &x.orderID, &x.Status, &x.Reason, &x.OrderCode, &at); err != nil {
				return err
			}
			x.CreatedAt = at.UTC().Format(isoTime)
			out.Items = append(out.Items, x)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM return_request WHERE store_id = $1 AND ($2::text IS NULL OR status::text = $2)", tx.StoreID(), status).Scan(&out.Total); err != nil {
			return err
		}
		for i := range out.Items {
			if out.Items[i].RefundAmount, err = previewReturn(ctx, tx, out.Items[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// previewReturn is what approving the return would refund, or nil when only the refund itself can tell: an order paid
// with store credit, or one whose unit prices are unproven.
func previewReturn(ctx context.Context, tx *tenancy.Tx, r returnRow) (*int64, error) {
	var credited bool
	o := order{id: r.orderID}
	var snapshot json.RawMessage
	err := tx.QueryRow(ctx, `SELECT o.currency, o.pricing_snapshot, EXISTS (SELECT 1 FROM account_credit_transaction t WHERE t.store_id = o.store_id AND t.order_id = o.id
		AND t.kind = 'REDEEM' AND t.status = 'POSTED') FROM "order" o WHERE o.id = $1 AND o.store_id = $2`, r.orderID, tx.StoreID()).Scan(&o.currency, &snapshot, &credited)
	if err != nil || credited {
		return nil, err
	}
	o.pricingSnapshot = snapshot
	lines, err := orderLines(ctx, tx, r.orderID, false)
	if err != nil {
		return nil, err
	}
	picked, err := returnLines(ctx, tx, r.ID)
	if err != nil || len(picked) == 0 {
		return nil, err
	}
	bases, err := unitBases(&o, lines, nil)
	if err != nil {
		return nil, nil // not computable here
	}
	var total int64
	for _, l := range picked {
		row := findLine(lines, l.OrderLineID)
		if row == nil {
			return nil, nil
		}
		amount, err := cashAmount(row, l.Quantity, bases[row.id], false)
		if err != nil {
			return nil, nil
		}
		total += amount
	}
	return &total, nil
}
