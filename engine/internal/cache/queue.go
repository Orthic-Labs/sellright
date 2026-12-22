package cache

import (
	"context"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// edge_purge_pending holds purges that are not done yet, so that a Cloudflare outage or a restart cannot leave old pages at the
// edge for their whole lifetime. It belongs to no tenant and holds URLs only.

const (
	giveUpAfter   = 10 // failed rounds
	claimLease    = 2 * time.Minute
	deadRetention = 30 * 24 * time.Hour
	drainBatch    = 20
)

// retryAfter is 30 s, 60 s, 2, 4 and 8 minutes, then 15 minutes.
func retryAfter(failures int) time.Duration {
	return min(15*time.Minute, 30*time.Second<<max(0, min(failures, 10)-1))
}

// insert returns "" for a store that does not exist.
func insert(ctx context.Context, tx *tenancy.Tx, event Event, slug string, what spec) (id string, err error) {
	raw, err := jsonx.Marshal(what)
	if err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO edge_purge_pending (store_id, store_slug, event, spec)
		SELECT id, $1, $2, $3::text::jsonb FROM store WHERE slug = $1 RETURNING id::text`, slug, string(event), string(raw)).Scan(&id)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

func (s *Service) exec(ctx context.Context, sql string, args ...any) error {
	return s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// settle records the immediate attempt.
func (s *Service) settle(id string, outcome Outcome) error {
	if outcome != Failed {
		return s.exec(s.base, "DELETE FROM edge_purge_pending WHERE id = $1", id)
	}
	return s.exec(s.base, `UPDATE edge_purge_pending SET attempts = attempts + 1, next_attempt_at = now() + make_interval(secs => $2::double precision),
		last_error = 'immediate attempt failed' WHERE id = $1 AND status = 'pending'`, id, retryAfter(1).Seconds())
}

// Drained counts what one pass did.
type Drained struct{ Purged, Retried, Dead int }

// Drain retries due purges once each. The scheduler calls it every 45 seconds. A row it claims is invisible to other passes
// for two minutes.
func (s *Service) Drain(ctx context.Context) (Drained, error) {
	type due struct {
		id, slug, event, spec string
		attempts              int
	}
	var rows []due
	err := s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		r, err := tx.Query(ctx, `WITH due AS (
				SELECT id FROM edge_purge_pending WHERE status = 'pending' AND next_attempt_at <= now()
				ORDER BY next_attempt_at, id LIMIT $1 FOR UPDATE SKIP LOCKED)
			UPDATE edge_purge_pending e SET next_attempt_at = now() + make_interval(secs => $2::double precision)
			FROM due WHERE e.id = due.id RETURNING e.id::text, e.store_slug, e.event, e.spec::text, e.attempts`, drainBatch, claimLease.Seconds())
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var d due
			if err := r.Scan(&d.id, &d.slug, &d.event, &d.spec, &d.attempts); err != nil {
				return err
			}
			rows = append(rows, d)
		}
		return r.Err()
	})
	var out Drained
	if err != nil {
		return out, err
	}
	for _, d := range rows {
		outcome := Skipped
		if what, ok := parseSpec(d.spec); ok {
			outcome = s.run(ctx, Event(d.event), d.slug, what, 1, true)
		} else {
			s.log.Error("edge_purge_pending row has an unreadable spec; dropping it", "id", d.id, "storeSlug", d.slug, "event", d.event)
		}
		failures := d.attempts + 1
		switch {
		case outcome != Failed:
			out.Purged++
			err = s.exec(ctx, "DELETE FROM edge_purge_pending WHERE id = $1", d.id)
		case failures >= giveUpAfter:
			out.Dead++
			s.log.Error("durable cache purge gave up; the edge may serve stale content until its TTL ends", "alert", "cache_purge_failed", "dead", true, "event", d.event, "storeSlug", d.slug, "attempts", failures, "id", d.id)
			err = s.exec(ctx, "UPDATE edge_purge_pending SET status = 'dead', attempts = $2, last_error = 'gave up' WHERE id = $1", d.id, failures)
		default:
			out.Retried++
			err = s.exec(ctx, `UPDATE edge_purge_pending SET attempts = $2, next_attempt_at = now() + make_interval(secs => $3::double precision), last_error = 'retry failed' WHERE id = $1`,
				d.id, failures, retryAfter(failures).Seconds())
		}
		if err != nil {
			return out, err
		}
	}
	return out, s.exec(ctx, "DELETE FROM edge_purge_pending WHERE status = 'dead' AND created_at < now() - make_interval(secs => $1::double precision)", deadRetention.Seconds())
}
