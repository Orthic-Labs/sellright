package locks

import (
	"context"
	"fmt"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func (l *Locker) plan(ctx context.Context, tx *tenancy.Tx, subjects []Subject) (Plan, error) {
	var plan Plan
	for _, s := range subjects {
		p, err := planOne(ctx, tx, s)
		if err != nil {
			return Plan{}, err
		}
		plan = union(plan, p)
		for _, contribute := range l.contributors {
			if p, err = contribute(ctx, tx, s); err != nil {
				return Plan{}, err
			}
			plan = union(plan, p)
		}
	}
	if len(plan.OrderIDs) > 0 { // an order's holds are always locked with the order
		ids, err := column(ctx, tx, "SELECT id::text FROM order_reservation WHERE store_id = $1 AND order_id = ANY($2::text[]::uuid[])", tx.StoreID(), plan.OrderIDs)
		if err != nil {
			return Plan{}, err
		}
		plan = union(plan, Plan{ReservationIDs: ids})
	}
	return plan, nil
}

func planOne(ctx context.Context, tx *tenancy.Tx, subject Subject) (p Plan, err error) {
	store := tx.StoreID()
	switch s := subject.(type) {
	case OrderSubject:
		p.OrderIDs = []string{s.OrderID}
		p.LicenseIDs, err = column(ctx, tx, "SELECT id::text FROM license WHERE store_id = $1 AND order_id = $2", store, s.OrderID)
	case CustomerSubject:
		p.OrderIDs, err = column(ctx, tx, `SELECT id::text FROM "order" WHERE store_id = $1 AND customer_id = $2`, store, s.CustomerID)
		if err == nil && !s.OrdersOnly {
			p.LicenseIDs, err = column(ctx, tx, "SELECT id::text FROM license WHERE store_id = $1 AND customer_id = $2", store, s.CustomerID)
		}
	case LoyaltySubject:
		// The predicate of the held-back edit earn settlement: the plan must cover every order it patches.
		p.OrderIDs, err = column(ctx, tx, `SELECT id::text FROM "order" WHERE store_id = $1 AND customer_id = $2
			AND metadata->'loyalty'->'deferredEarn' IS NOT NULL`, store, s.CustomerID)
	case CheckoutSubject:
		if s.SourceLicenseID != "" {
			p.LicenseIDs = []string{s.SourceLicenseID}
		}
	case NotificationSubject:
		return planPurchases(ctx, tx, []PurchaseID{s.Purchase})
	case LinkSubject:
		return planPurchases(ctx, tx, s.Purchases)
	default:
		return p, fmt.Errorf("unknown lock subject %T", subject)
	}
	return p, err
}

// planPurchases adds the licence bound to each purchase. A purchase without a row contributes its identity only.
func planPurchases(ctx context.Context, tx *tenancy.Tx, purchases []PurchaseID) (Plan, error) {
	p := Plan{Purchases: slices.Clone(purchases)}
	for _, id := range purchases {
		ids, err := column(ctx, tx, `SELECT license_id::text FROM storekit_purchase
			WHERE store_id = $1 AND environment = $2 AND original_transaction_id = $3 AND license_id IS NOT NULL`,
			tx.StoreID(), id.Environment, id.OriginalTransactionID)
		if err != nil {
			return Plan{}, err
		}
		p.LicenseIDs = append(p.LicenseIDs, ids...)
	}
	return p, nil
}

func union(a, b Plan) Plan {
	return Plan{
		Purchases:      merge(a.Purchases, b.Purchases),
		LicenseIDs:     merge(a.LicenseIDs, b.LicenseIDs),
		OrderIDs:       merge(a.OrderIDs, b.OrderIDs),
		ReservationIDs: merge(a.ReservationIDs, b.ReservationIDs),
	}
}

// merge returns the distinct values of a then b in a new slice.
func merge[T comparable](a, b []T) []T {
	var out []T
	seen := make(map[T]bool, len(a)+len(b))
	for _, v := range slices.Concat(a, b) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func subset(a, b Plan) bool {
	ids := func(a, b []string) bool {
		have := make(map[string]bool, len(b))
		for _, id := range b {
			have[canonical(id)] = true
		}
		return !slices.ContainsFunc(a, func(id string) bool { return !have[canonical(id)] })
	}
	return ids(a.LicenseIDs, b.LicenseIDs) && ids(a.OrderIDs, b.OrderIDs) && ids(a.ReservationIDs, b.ReservationIDs) &&
		!slices.ContainsFunc(a.Purchases, func(p PurchaseID) bool {
			return !slices.ContainsFunc(b.Purchases, func(q PurchaseID) bool { return p.Key() == q.Key() })
		})
}
