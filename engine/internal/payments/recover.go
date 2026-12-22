package payments

import (
	"context"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// RecoverOptions bounds a recovery pass.
type RecoverOptions struct {
	MinAge      time.Duration // younger attempts are still in somebody's hands
	MaxAttempts int           // then a person takes over
	Backoff     time.Duration // the first wait; it doubles up to six hours
	Now         time.Time
	// Session takes a Sezzle session further than asking about it: capture, release or expire. nil leaves sessions alone.
	Session func(ctx context.Context, storeID string, a *Attempt, now time.Time) (resolved bool, note string, err error)
	// DryRun asks the providers and records what they say, and changes nothing else.
	DryRun bool
}

const recoverBatch = 50

// RecoverCharges asks the providers about one store's payments that never got a clear answer: the process died, the
// response was lost, or the shopper left Sezzle's page. Until one is resolved its order can be neither paid nor cancelled.
func (s *Service) RecoverCharges(ctx context.Context, storeID string, o RecoverOptions) (checked, resolved, manual int, err error) {
	if o.Now.IsZero() {
		o.Now = effects.Now()
	}
	methods := []string{string(gateway.NMI)}
	if o.Session != nil {
		methods = append(methods, string(gateway.Sezzle))
	}
	var rows []*Attempt
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		// Due rows are chosen before the limit, longest waiting first, so attempts that back off cannot crowd out new ones.
		rows, err = queryAttempts(ctx, tx, `method = ANY($5) AND operation IN ('charge', 'session') AND status IN ('processing', 'unknown', 'pending') AND created_at < $2
			AND coalesce((context->'recovery'->>'manual')::boolean, false) = false AND coalesce(context->'recovery'->>'nextAt', '') <= $3
			ORDER BY coalesce(context->'recovery'->>'nextAt', ''), created_at, id LIMIT $4`, o.Now.Add(-o.MinAge), iso(o.Now), recoverBatch, methods)
		return err
	})
	if err != nil {
		return 0, 0, 0, err
	}
	for _, a := range rows {
		checked++
		done, note, e := s.recoverOne(ctx, storeID, a, o)
		if e != nil {
			note = "error:" + clip(e, 120)
		}
		if done {
			resolved++
		}
		if done || o.DryRun {
			continue
		}
		next := recoveryOf(a).next(note, o.MaxAttempts, o.Now, o.Backoff)
		b, err := jsonx.Marshal(next)
		if err != nil {
			return checked, resolved, manual, err
		}
		err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			n, err := tx.Exec(ctx, `UPDATE payment_attempt SET context = coalesce(context, '{}'::jsonb) || jsonb_build_object('recovery', $3::text::jsonb)
				WHERE id = $1 AND store_id = $2 AND status IN ('processing', 'unknown', 'pending')`, a.ID, storeID, string(b))
			if err != nil || n == 0 || !next.Manual {
				return err
			}
			manual++
			return effects.Audit(ctx, tx, "system:gateway-recovery", "payment_attempt", a.ID, "reconciliation_required",
				map[string]any{"method": a.Method, "orderId": a.OrderID, "tries": next.Tries, "lastError": note})
		})
		if err != nil {
			return checked, resolved, manual, err
		}
	}
	return checked, resolved, manual, nil
}

func (s *Service) recoverOne(ctx context.Context, storeID string, a *Attempt, o RecoverOptions) (resolved bool, note string, err error) {
	if deref(a.ProviderRef) != "" || a.Method == string(gateway.NMI) {
		v, err := s.Verify(ctx, storeID, a.ID)
		if err != nil || slices.Contains([]string{"settled", "failed"}, v.Status) {
			return err == nil, "", err
		}
	}
	switch {
	case a.Method == string(gateway.NMI):
		return false, "nmi_unresolved", nil
	case deref(a.ProviderRef) == "":
		return false, "sezzle_reference_missing", nil
	}
	return o.Session(ctx, storeID, a, o.Now)
}
