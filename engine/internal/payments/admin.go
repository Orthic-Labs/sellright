package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The Payment reconciliation page. Every handler expects the admin middleware in front of it.

func (s *Service) staff(r *http.Request, write bool) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err == nil && write {
		err = auth.RequireWrite(st)
	}
	if err == nil {
		err = auth.RequirePermission(st, "refunds")
	}
	return admin, st, err
}

func refusal(status int, message string) error { return httpx.NewError(status, "", message) }

// rowJSON selects a row as one JSON object with the source's key order. A column is "key:column"; "key@column" is a
// timestamp.
func rowJSON(table, columns string) string {
	var parts []string
	for _, c := range strings.Fields(columns) {
		if key, col, ok := strings.Cut(c, "@"); ok {
			parts = append(parts, "'"+key+"', to_char(date_trunc('milliseconds', "+table+"."+col+") AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"')")
		} else {
			key, col, _ := strings.Cut(c, ":")
			parts = append(parts, "'"+key+"', "+table+"."+col)
		}
	}
	return "json_build_object(" + strings.Join(parts, ", ") + ")"
}

const (
	attemptJSON = `id:id storeId:store_id orderId:order_id paymentId:payment_id operation:operation method:method accountId:account_id mode:mode amount:amount currency:currency
		idempotencyKey:idempotency_key fingerprint:fingerprint status:status providerRef:provider_ref context:context result:result providerStatus:provider_status
		providerObservedAt@provider_observed_at createdAt@created_at updatedAt@updated_at`
	eventJSON = `id:id storeId:store_id method:method accountId:account_id mode:mode eventId:event_id eventType:event_type providerRef:provider_ref status:status attempts:attempts
		details:details lastError:last_error createdAt@created_at updatedAt@updated_at`
	auditJSON  = `id:id storeId:store_id actor:actor entity:entity entityId:entity_id action:action fromState:from_state toState:to_state data:data at@at`
	effectJSON = `id:id storeId:store_id operationKind:operation_kind operationId:operation_id effectKind:effect_kind payloadVersion:payload_version payload:payload status:status
		claimToken:claim_token claimedAt@claimed_at attempts:attempts nextAttemptAt@next_attempt_at firstFailedAt@first_failed_at lastError:last_error result:result
		resolution:resolution resolvedBy:resolved_by createdAt@created_at updatedAt@updated_at`
)

func jsonRows(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var b json.RawMessage
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Reconciliation is GET /v1/admin/payment-reconciliation: everything about money that still needs somebody.
func (s *Service) Reconciliation(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, false)
	if err != nil {
		return err
	}
	var out struct {
		Attempts    []json.RawMessage `json:"attempts"`
		Events      []json.RawMessage `json:"events"`
		Alerts      []json.RawMessage `json:"alerts"`
		Effects     []json.RawMessage `json:"effects"`
		AfterCancel []json.RawMessage `json:"paymentsAfterCancel"`
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		for _, q := range []struct {
			dst *[]json.RawMessage
			sql string
		}{
			{&out.Attempts, "SELECT " + rowJSON("a", attemptJSON) + ` FROM payment_attempt a WHERE a.store_id = $1 AND (a.status IN ('processing', 'pending', 'unknown')
				OR a.operation = 'intent' AND a.status IN ` + sweepable + `) ORDER BY a.updated_at DESC LIMIT 100`},
			{&out.Events, "SELECT " + rowJSON("e", eventJSON) + " FROM gateway_event e WHERE e.store_id = $1 AND e.status IN ('pending', 'manual') ORDER BY e.updated_at DESC LIMIT 100"},
			{&out.Alerts, "SELECT " + rowJSON("a", auditJSON) + ` FROM audit_log a WHERE a.store_id = $1 AND a.entity = 'order' AND a.action IN ('payment_after_cancel', 'stripe_verify_failed',
				'duplicate_payment', 'stripe_mode_mismatch', 'stripe_intent_unresolvable') ORDER BY a.at DESC LIMIT 100`},
			{&out.Effects, "SELECT " + rowJSON("e", effectJSON) + ` FROM order_pending_effect e WHERE e.store_id = $1 AND (e.status = 'terminal' AND e.resolution IS NULL AND e.resolved_by IS NULL
				OR e.status = 'pending' AND e.first_failed_at IS NOT NULL) ORDER BY e.updated_at DESC, e.id LIMIT 100`},
			{&out.AfterCancel, `SELECT json_build_object('id', a.id, 'orderId', a.entity_id, 'orderCode', o.code, 'orderState', o.state, 'data', a.data, 'createdAt',
				to_char(date_trunc('milliseconds', a.at) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')) FROM audit_log a LEFT JOIN "order" o ON o.id::text = a.entity_id AND o.store_id = a.store_id
				WHERE a.store_id = $1 AND a.entity = 'order' AND a.action = 'payment_after_cancel' ORDER BY a.at DESC LIMIT 100`},
		} {
			if *q.dst, err = jsonRows(ctx, tx, q.sql, st.StoreID); err != nil {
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

// Archives is GET /v1/admin/payment-archives: payments of the previous platform, for reading. What they said is not
// evidence of a currency, and nothing can be done to them.
func (s *Service) Archives(w http.ResponseWriter, r *http.Request) error {
	limit, err := input.Query(r.URL.Query(), "limit", 25, 1, 100)
	if err != nil {
		return err
	}
	offset, err := input.Query(r.URL.Query(), "offset", 0, 0, 0)
	if err != nil {
		return err
	}
	_, st, err := s.staff(r, false)
	if err != nil {
		return err
	}
	out := struct {
		Total  int64             `json:"total"`
		Items  []json.RawMessage `json:"items"`
		Limit  int64             `json:"limit"`
		Offset int64             `json:"offset"`
	}{Limit: limit, Offset: offset}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM financial_payment_archive WHERE store_id = $1", st.StoreID).Scan(&out.Total); err != nil {
			return err
		}
		out.Items, err = jsonRows(ctx, tx, `SELECT json_build_object('id', id, 'sourceKey', source_key, 'sourceId', source_id, 'sourceDigest', source_digest, 'sourceCreatedAt', source_created_at,
			'sourceOrderId', source_order_id, 'method', method, 'state', state, 'amount', amount, 'transactionId', transaction_id, 'importCurrencyContext', import_currency_context,
			'refundCount', cardinality(source_refunds), 'referenceCount', cardinality(source_references)) FROM financial_payment_archive WHERE store_id = $1 ORDER BY id DESC LIMIT $2 OFFSET $3`,
			st.StoreID, limit, offset)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

func pathUUID(r *http.Request) (string, bool) {
	id := r.PathValue("id")
	return id, input.UUID.MatchString(id)
}

// OverrideRelease is POST /v1/admin/payment-reconciliation/reservations/{id}/override-release: staff take responsibility for
// freeing what a cancelled order still holds because its provider never gave a final answer.
func (s *Service) OverrideRelease(w http.ResponseWriter, r *http.Request) error {
	id, ok := pathUUID(r)
	if !ok {
		return input.Invalid("id")
	}
	body, err := input.Body(r)
	if err != nil {
		return err
	}
	reason := body.Text("reason", true, 0, 0, nil)
	if err := body.Err(); err != nil {
		return err
	}
	if n := jsnum.Len(jsnum.Trim(*reason)); n < 10 || n > 500 {
		return input.Invalid("reason")
	}
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	var orderID string
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT order_id::text FROM order_reservation WHERE id = $1 AND store_id = $2 LIMIT 1", id, st.StoreID).Scan(&orderID)
	})
	if tenancy.NoRows(err) {
		return refusal(http.StatusNotFound, "Reservation not found")
	}
	if err != nil {
		return err
	}
	ids := []string{}
	err = s.Locker.WithLockedSet(r.Context(), st.StoreID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		ids = ids[:0]
		released, err := s.Reservations.OverrideRelease(ctx, tx, held, orderID, *reason)
		for _, row := range released {
			ids = append(ids, row.ID)
		}
		return err
	})
	var rule *reservation.RuleError
	if errors.As(err, &rule) {
		return refusal(http.StatusConflict, rule.Message)
	}
	if err != nil {
		return unreconciled(err)
	}
	if len(ids) == 0 {
		return refusal(http.StatusConflict, "No held reservation to release on this order")
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return effects.Audit(ctx, tx, admin.Email, "order", orderID, "reservation_override_release", map[string]any{"reservationIds": ids, "reason": jsnum.Trim(*reason)})
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Released       int      `json:"released"`
		OrderID        string   `json:"orderId"`
		ReservationIDs []string `json:"reservationIds"`
	}{len(ids), orderID, ids})
}

// ApproveIssuance is POST /v1/admin/payment-reconciliation/effects/{id}/approve-issuance. Only a person may do it.
func (s *Service) ApproveIssuance(w http.ResponseWriter, r *http.Request) error {
	id, ok := pathUUID(r)
	if !ok {
		return input.Invalid("id")
	}
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return err
	}
	if _, err := auth.RequireStore(admin, r); err != nil {
		return err
	}
	if err := auth.RequireHuman(admin); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	done, err := s.Settlement.ApproveIssuance(r.Context(), st.StoreID, id, settlement.Approver{AdminUserID: admin.ID, Email: admin.Email})
	var refused *settlement.ApprovalError
	if errors.As(err, &refused) {
		return httpx.NewError(refused.Status, refused.Code, refused.Message)
	}
	if err != nil {
		return unreconciled(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		EffectID        string            `json:"effectId"`
		OrderID         string            `json:"orderId"`
		Approved        bool              `json:"approved"`
		AlreadyApproved bool              `json:"alreadyApproved"`
		Status          settlement.Status `json:"status"`
	}{done.EffectID, done.OrderID, true, !done.ApprovedNow, done.Status})
}

type queued struct {
	Queued bool `json:"queued"`
}

// RetryEffect is POST /v1/admin/payment-reconciliation/effects/{id}/retry.
func (s *Service) RetryEffect(w http.ResponseWriter, r *http.Request) error {
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	id, ok := pathUUID(r)
	if !ok {
		return refusal(http.StatusNotFound, "Effect not found")
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		ok, err := settlement.Requeue(ctx, tx, id)
		if err != nil {
			return err
		}
		if !ok {
			return refusal(http.StatusConflict, "Effect is not awaiting manual review")
		}
		_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action) VALUES ($1, $2, 'order_pending_effect', $3, 'effect_requeued')", st.StoreID, admin.Email, id)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, queued{true})
}

// RetryEvent is POST /v1/admin/payment-reconciliation/events/{id}/retry.
func (s *Service) RetryEvent(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	id, ok := pathUUID(r)
	if !ok {
		return refusal(http.StatusNotFound, "Event not found")
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "UPDATE gateway_event SET status = 'pending', attempts = 0, last_error = NULL, updated_at = $3 WHERE id = $1 AND store_id = $2 AND status = 'manual'", id, st.StoreID, effects.Now())
		if err == nil && n == 0 {
			err = refusal(http.StatusConflict, "Event is not awaiting manual review")
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, queued{true})
}

// VerifyAttempt is POST /v1/admin/payment-reconciliation/{id}/verify. When the provider's reference was lost with its
// answer, staff can give it here; the provider still has to confirm that it is this attempt, account and amount.
func (s *Service) VerifyAttempt(w http.ResponseWriter, r *http.Request) error {
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	r = r.WithContext(context.WithoutCancel(r.Context())) // a closed tab must not leave the audit row out
	id, ok := pathUUID(r)
	if !ok {
		return refusal(http.StatusNotFound, "Payment not found")
	}
	ref, err := givenReference(r)
	if err != nil {
		return err
	}
	a, err := s.attempt(r.Context(), st.StoreID, id)
	if err != nil {
		return err
	}
	if a == nil {
		return refusal(http.StatusNotFound, "Payment not found")
	}
	var code string
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, `SELECT code FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, a.OrderID, st.StoreID).Scan(&code)
	})
	if tenancy.NoRows(err) {
		return refusal(http.StatusNotFound, "Order not found")
	}
	if err != nil {
		return err
	}
	if ref != "" {
		err := s.locked(r.Context(), st.StoreID, code, func(ctx context.Context) error {
			return s.DB.WithStore(ctx, st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
				current, err := refunds.FindAttempt(ctx, tx, "id = $2 LIMIT 1 FOR UPDATE", id)
				if err != nil {
					return err
				}
				if current == nil || current.Method != string(gateway.NMI) && current.Method != string(gateway.Sezzle) {
					return refusal(http.StatusConflict, "Unsupported reconciliation")
				}
				if deref(current.ProviderRef) != "" && *current.ProviderRef != ref {
					return refusal(http.StatusConflict, "Payment reference is immutable")
				}
				if _, err := tx.Exec(ctx, "UPDATE payment_attempt SET provider_ref = $3, updated_at = $4 WHERE id = $1 AND store_id = $2", id, st.StoreID, ref, effects.Now()); err != nil {
					return err
				}
				return effects.Audit(ctx, tx, admin.Email, "payment_attempt", id, "bind_provider_reference", map[string]any{"providerRef": ref})
			})
		})
		if err != nil {
			return err
		}
	}
	v, err := s.Verify(r.Context(), st.StoreID, id)
	var known *Error
	if errors.As(err, &known) {
		status := known.Status
		if status == http.StatusServiceUnavailable {
			status = http.StatusBadGateway
		}
		return refusal(status, known.Message)
	}
	if err != nil {
		return unreconciled(err)
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return effects.Audit(ctx, tx, admin.Email, "payment_attempt", id, "verify_gateway", map[string]any{"status": v.Status})
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, v)
}

// givenReference reads the optional body. A body that is not JSON counts as empty; an unknown field is refused.
func givenReference(r *http.Request) (string, error) {
	var raw json.RawMessage
	if json.NewDecoder(r.Body).Decode(&raw) != nil {
		return "", nil
	}
	bad := refusal(http.StatusBadRequest, "Invalid reconciliation request")
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return "", bad
	}
	v, sent := o["providerRef"]
	if !sent {
		if len(o) > 0 {
			return "", bad
		}
		return "", nil
	}
	ref := text(v)
	if n := jsnum.Len(ref); n < 1 || n > 200 || len(o) > 1 {
		return "", bad
	}
	return ref, nil
}

// ReconcileStripe is POST /v1/admin/payment-reconciliation/orders/{code}/stripe-reconcile.
func (s *Service) ReconcileStripe(w http.ResponseWriter, r *http.Request) error {
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	r = r.WithContext(context.WithoutCancel(r.Context()))
	code := r.PathValue("code")
	out, err := s.ReconcileOrder(r.Context(), st.StoreID, OrderRef{Code: code}, admin.Email, true)
	if err != nil {
		return err
	}
	if !out.Found {
		return refusal(http.StatusNotFound, "Order not found")
	}
	err = s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return effects.Audit(ctx, tx, admin.Email, "order", code, "stripe_reconcile", map[string]any{"state": out.State, "intents": out.Intents})
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}
