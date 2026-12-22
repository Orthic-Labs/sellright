package manifest

import (
	"context"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// catalog_manifest_pending records that a store is owed a publication. It is written before the attempt and removed only by
// the attempt that covered it, so a crash in between is noticed by Drain. The table belongs to no tenant.

// pending is the marker one trigger wrote. The token is the database's own timestamp text: a Go or JavaScript time would
// round it, and a rounded token would never match.
type pending struct {
	token string
	full  bool // another trigger was already waiting, in this process or another: what it changed is not known here
}

func mark(ctx context.Context, db *tenancy.DB, storeID, storeSlug string) (p pending, err error) {
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO catalog_manifest_pending (store_id, store_slug, requested_at) VALUES ($1, $2, clock_timestamp())
			ON CONFLICT (store_id) DO NOTHING RETURNING requested_at::text`, storeID, storeSlug).Scan(&p.token)
		if !tenancy.NoRows(err) {
			return err
		}
		p.full = true
		return tx.QueryRow(ctx, `INSERT INTO catalog_manifest_pending (store_id, store_slug, requested_at) VALUES ($1, $2, clock_timestamp())
			ON CONFLICT (store_id) DO UPDATE SET store_slug = EXCLUDED.store_slug,
				requested_at = GREATEST(clock_timestamp(), catalog_manifest_pending.requested_at + interval '1 microsecond')
			RETURNING requested_at::text`, storeID, storeSlug).Scan(&p.token)
	})
	return p, err
}

// clearMark acknowledges exactly the marker a publication covered. A newer trigger has moved the timestamp and stays.
func clearMark(ctx context.Context, db *tenancy.DB, storeID, token string) error {
	return db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM catalog_manifest_pending WHERE store_id = $1 AND requested_at = $2::text::timestamptz", storeID, token)
		return err
	})
}

type stalePending struct {
	storeID, storeSlug, token string
	requestedAt               time.Time
}

func stale(ctx context.Context, db *tenancy.DB, age time.Duration) (out []stalePending, err error) {
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		out, err = each(ctx, tx, `SELECT store_id::text, store_slug, requested_at::text, requested_at FROM catalog_manifest_pending
			WHERE requested_at < now() - make_interval(secs => $1::double precision)`, []any{age.Seconds()},
			func(r interface{ Scan(...any) error }) (p stalePending, err error) {
				return p, r.Scan(&p.storeID, &p.storeSlug, &p.token, &p.requestedAt)
			})
		return err
	})
	return out, err
}
