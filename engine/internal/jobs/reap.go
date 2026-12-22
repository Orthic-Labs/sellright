package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Reaper removes rows that have served their purpose. Every statement works on a bounded batch, oldest first, and leaves
// alone what somebody else holds.
type Reaper struct {
	DB  *tenancy.DB
	Log *slog.Logger
}

const (
	globalBatch  = 1000
	globalRounds = 50
	outboxRounds = 20
	storeBatch   = 500
)

func (r *Reaper) global(ctx context.Context, apply bool, count, remove string, args ...any) (total int64, err error) {
	if !apply {
		err = r.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error { return tx.QueryRow(ctx, count, args...).Scan(&total) })
		return total, err
	}
	for range globalRounds {
		if ctx.Err() != nil {
			break
		}
		var n int64
		if err := r.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			n, err = tx.Exec(ctx, remove, append(args, globalBatch)...)
			return err
		}); err != nil {
			return total, err
		}
		if total += n; n < globalBatch {
			break
		}
	}
	return total, nil
}

func days(n float64) (time.Time, error) {
	if !(n > 0) {
		return time.Time{}, errors.New("a retention must be a positive number of days")
	}
	return time.Now().Add(-time.Duration(n * float64(24*time.Hour))), nil
}

// ProcessedEvents forgets which provider events were seen, long after a provider would repeat one.
func (r *Reaper) ProcessedEvents(ctx context.Context, apply bool, retention float64) (int64, error) {
	cutoff, err := days(retention)
	if err != nil {
		return 0, err
	}
	return r.global(ctx, apply, "SELECT count(*) FROM processed_event WHERE processed_at < $1",
		"DELETE FROM processed_event WHERE id IN (SELECT id FROM processed_event WHERE processed_at < $1 ORDER BY processed_at, id LIMIT $2 FOR UPDATE SKIP LOCKED)", cutoff)
}

// Sessions deletes sessions a week after they ended, and imported ones as soon as they no longer work.
func (r *Reaper) Sessions(ctx context.Context, apply bool) (int64, error) {
	cutoff, err := days(7)
	if err != nil {
		return 0, err
	}
	return r.global(ctx, apply, "SELECT count(*) FROM session WHERE expires_at < $1 OR legacy_expires_at < $2",
		"DELETE FROM session WHERE id IN (SELECT id FROM session WHERE expires_at < $1 OR legacy_expires_at < $2 ORDER BY expires_at, id LIMIT $3 FOR UPDATE SKIP LOCKED)", cutoff, time.Now())
}

// SignInSteps deletes challenges and one-time tokens an hour after they expired.
func (r *Reaper) SignInSteps(ctx context.Context) error {
	if err := r.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM admin_passkey_challenge WHERE expires_at < now() - interval '1 hour'"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM admin_auth_challenge WHERE expires_at < now() - interval '1 hour'")
		return err
	}); err != nil {
		return err
	}
	return EachStore(ctx, r.DB, func(ctx context.Context, id string) error {
		return r.DB.WithStore(ctx, id, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "DELETE FROM customer_passkey_challenge WHERE store_id = $1 AND expires_at < now() - interval '1 hour'", id)
			return err
		})
	})
}

type outboxRule struct {
	sent          bool // sent rows go after 30 days, given-up ones after 90
	count, remove string
}

func outboxRules() []outboxRule {
	return []outboxRule{
		{true, "SELECT count(*) FROM email_outbox WHERE store_id = $1 AND status = 'sent' AND coalesce(sent_at, updated_at) < $2",
			"DELETE FROM email_outbox WHERE id IN (SELECT id FROM email_outbox WHERE store_id = $1 AND status = 'sent' AND coalesce(sent_at, updated_at) < $2 ORDER BY coalesce(sent_at, updated_at), id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
		{false, "SELECT count(*) FROM email_outbox WHERE store_id = $1 AND status = 'dead' AND updated_at < $2",
			"DELETE FROM email_outbox WHERE id IN (SELECT id FROM email_outbox WHERE store_id = $1 AND status = 'dead' AND updated_at < $2 ORDER BY updated_at, id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
		{true, "SELECT count(*) FROM push_outbox WHERE store_id = $1 AND status = 'sent' AND coalesce(sent_at, updated_at) < $2",
			"DELETE FROM push_outbox WHERE id IN (SELECT id FROM push_outbox WHERE store_id = $1 AND status = 'sent' AND coalesce(sent_at, updated_at) < $2 ORDER BY coalesce(sent_at, updated_at), id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
		{false, "SELECT count(*) FROM push_outbox WHERE store_id = $1 AND status = 'dead' AND updated_at < $2",
			"DELETE FROM push_outbox WHERE id IN (SELECT id FROM push_outbox WHERE store_id = $1 AND status = 'dead' AND updated_at < $2 ORDER BY updated_at, id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
		{true, "SELECT count(*) FROM webhook_delivery WHERE store_id = $1 AND status = 'delivered' AND coalesce(delivered_at, updated_at) < $2",
			"DELETE FROM webhook_delivery WHERE id IN (SELECT id FROM webhook_delivery WHERE store_id = $1 AND status = 'delivered' AND coalesce(delivered_at, updated_at) < $2 ORDER BY coalesce(delivered_at, updated_at), id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
		{false, "SELECT count(*) FROM webhook_delivery WHERE store_id = $1 AND status = 'failed' AND updated_at < $2",
			"DELETE FROM webhook_delivery WHERE id IN (SELECT id FROM webhook_delivery WHERE store_id = $1 AND status = 'failed' AND updated_at < $2 ORDER BY updated_at, id LIMIT $3 FOR UPDATE SKIP LOCKED)"},
	}
}

// Outboxes deletes messages that were sent or given up long ago; docs/PRIVACY-DATA-RETENTION.md names the terms.
func (r *Reaper) Outboxes(ctx context.Context, apply bool) (total int64, err error) {
	now := time.Now()
	err = EachStore(ctx, r.DB, func(ctx context.Context, id string) error {
		for _, rule := range outboxRules() {
			cutoff := now.Add(-90 * 24 * time.Hour)
			if rule.sent {
				cutoff = now.Add(-30 * 24 * time.Hour)
			}
			for range outboxRounds {
				if ctx.Err() != nil {
					return nil
				}
				var n int64
				if err := r.DB.WithStore(ctx, id, func(ctx context.Context, tx *tenancy.Tx) (err error) {
					if !apply {
						return tx.QueryRow(ctx, rule.count, id, cutoff).Scan(&n)
					}
					n, err = tx.Exec(ctx, rule.remove, id, cutoff, storeBatch)
					return err
				}); err != nil {
					return err
				}
				if total += n; !apply || n < storeBatch {
					break
				}
			}
		}
		return nil
	})
	return total, err
}

// StuckWebhooks puts deliveries back in the queue whose worker died while it held them.
func (r *Reaper) StuckWebhooks(ctx context.Context, apply bool, grace float64) (total int64, err error) {
	if !(grace > 0) {
		return 0, errors.New("the grace period must be a positive number of minutes")
	}
	cutoff := time.Now().Add(-time.Duration(grace * float64(time.Minute)))
	err = EachStore(ctx, r.DB, func(ctx context.Context, id string) error {
		return r.DB.WithStore(ctx, id, func(ctx context.Context, tx *tenancy.Tx) error {
			var n int64
			if !apply {
				err := tx.QueryRow(ctx, "SELECT count(*) FROM webhook_delivery WHERE store_id = $1 AND status = 'processing' AND updated_at < $2", id, cutoff).Scan(&n)
				total += n
				return err
			}
			n, err := tx.Exec(ctx, `UPDATE webhook_delivery SET status = 'pending', claimed_at = NULL, updated_at = now(), last_error = coalesce(last_error, '') || $3
				WHERE store_id = $1 AND status = 'processing' AND updated_at < $2 AND id IN (
				  SELECT id FROM webhook_delivery WHERE store_id = $1 AND status = 'processing' AND updated_at < $2 ORDER BY updated_at, id LIMIT $4 FOR UPDATE SKIP LOCKED)`,
				id, cutoff, fmt.Sprintf(" [reaped after %vm stuck]", grace), storeBatch)
			total += n
			return err
		})
	})
	return total, err
}
