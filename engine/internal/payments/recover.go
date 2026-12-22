package payments

import (
	"context"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// RecoverOptions bounds a recovery pass.
type RecoverOptions struct {
	MinAge      time.Duration // younger attempts are still in somebody's hands
	MaxAttempts int           // then a person takes over
	Backoff     time.Duration // the first wait; it doubles up to six hours
	Now         time.Time
}

const recoverBatch = 50

// RecoverCharges asks NMI about one store's charges that never got a clear answer: the process died, or the response was
// lost. Until one is resolved its order can be neither paid nor cancelled. Sezzle attempts are left for an engine that
// serves them.
func (s *Service) RecoverCharges(ctx context.Context, storeID string, o RecoverOptions) (checked, resolved, manual int, err error) {
	if o.Now.IsZero() {
		o.Now = effects.Now()
	}
	var rows []*Attempt
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		// Due rows are chosen before the limit, longest waiting first, so attempts that back off cannot crowd out new ones.
		rows, err = queryAttempts(ctx, tx, `method = 'nmi' AND operation = 'charge' AND status IN ('processing', 'unknown', 'pending') AND created_at < $2
			AND coalesce((context->'recovery'->>'manual')::boolean, false) = false AND coalesce(context->'recovery'->>'nextAt', '') <= $3
			ORDER BY coalesce(context->'recovery'->>'nextAt', ''), created_at, id LIMIT $4`, o.Now.Add(-o.MinAge), iso(o.Now), recoverBatch)
		return err
	})
	if err != nil {
		return 0, 0, 0, err
	}
	for _, a := range rows {
		checked++
		note := "nmi_unresolved"
		v, e := s.Verify(ctx, storeID, a.ID)
		if e != nil {
			note = "error:" + clip(e, 120)
		} else if slices.Contains([]string{"settled", "failed"}, v.Status) {
			resolved++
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
