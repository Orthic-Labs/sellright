package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Both the e-mail and the push outbox try five times: after 1 and 5 minutes, half an hour and two hours.
const (
	outboxTries = 5
	outboxBatch = 50
	// claimLife is how old a claim must be before another pass takes it: its owner has died.
	claimLife = 10 * time.Minute
	// drainFor is how long Drain starts new batches: the job runs every minute.
	drainFor = 45 * time.Second
)

func outboxWait(attempts int) time.Duration {
	waits := [...]time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 12 * time.Hour}
	return waits[min(max(attempts, 1), len(waits))-1]
}

// Batch bounds what a pass takes from one store.
func batch(limit, def int) int { return min(500, max(1, cmpOr(limit, def))) }

func cmpOr(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// storeIDs lists the stores through the caller's own pool; the registry's list would take a shopper's connection.
func storeIDs(ctx context.Context, db *tenancy.DB) (ids []string, err error) {
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		ids, err = collect(ctx, tx, func(scan func(...any) error) (id string, err error) { return id, scan(&id) }, "SELECT id::text FROM store ORDER BY id")
		return err
	})
	return ids, err
}

func collect[T any](ctx context.Context, tx *tenancy.Tx, scan func(func(...any) error) (T, error), sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// claimed is what every outbox row has while a pass holds it. The attempt number is the claim's fence: whoever claims the
// row later has a higher one, and then this pass can no longer record anything.
type claimed struct {
	id       string
	attempts int
}

// Emails sends due mail.
type Emails struct {
	DB     *tenancy.DB
	Mailer *Mailer
	Log    *slog.Logger
	Limit  int // per store and pass; 0 is 50
}

type emailRow struct {
	claimed
	kind, recipient string
	payload         []byte
}

// Drain passes until no store has a full batch waiting, or a minute's job has had its time: an import can queue thousands (#563).
// The stores take turns, a batch each.
func (e *Emails) Drain(ctx context.Context) (sent, dead int, err error) {
	for start, more := time.Now(), true; more && err == nil && ctx.Err() == nil && time.Since(start) < drainFor; {
		var s, d int
		s, d, more, err = e.pass(ctx)
		sent, dead = sent+s, dead+d
	}
	return sent, dead, err
}

// Pass sends every store's due mail once. When ctx ends it finishes the mail in hand and gives the others back.
func (e *Emails) Pass(ctx context.Context) (sent, dead int, err error) {
	sent, dead, _, err = e.pass(ctx)
	return sent, dead, err
}

// pass is Pass; more says that some store had a full batch.
func (e *Emails) pass(ctx context.Context) (sent, dead int, more bool, err error) {
	stores, err := storeIDs(ctx, e.DB)
	if err != nil {
		return 0, 0, false, err
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			return sent, dead, more, nil
		}
		due, err := e.claim(ctx, store)
		if err != nil {
			return sent, dead, false, err
		}
		more = more || len(due) == batch(e.Limit, outboxBatch)
		for i, row := range due {
			if ctx.Err() != nil {
				return sent, dead, false, e.release(ctx, store, due[i:])
			}
			// Once it is this mail's turn a stop waits for it: a cancelled renewal would leave the rest of the batch claimed.
			if ours, err := e.renew(context.WithoutCancel(ctx), store, row.claimed); err != nil {
				return sent, dead, false, err
			} else if !ours {
				continue
			}
			var mail Mail
			failure := json.Unmarshal(row.payload, &mail)
			if failure == nil {
				failure = e.Mailer.Send(context.WithoutCancel(ctx), store, mail)
			}
			gone, ours, err := e.finish(context.WithoutCancel(ctx), store, row, failure)
			switch {
			case err != nil:
				return sent, dead, false, err
			case ours && failure == nil:
				sent++
			case gone:
				dead++
			}
		}
		if len(due) > 0 {
			e.Log.Info("emails attempted", "storeId", store, "attempted", len(due))
		}
	}
	return sent, dead, more, nil
}

func (e *Emails) claim(ctx context.Context, store string) (rows []emailRow, err error) {
	err = e.DB.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err = collect(ctx, tx, func(scan func(...any) error) (r emailRow, err error) {
			return r, scan(&r.id, &r.kind, &r.recipient, &r.payload, &r.attempts)
		}, `UPDATE email_outbox eo SET status = 'processing', attempts = eo.attempts + 1, updated_at = now(), claimed_at = now()
			WHERE eo.id = ANY(ARRAY(SELECT id FROM email_outbox
			  WHERE store_id = $1 AND (status = 'pending' AND next_attempt_at <= now() OR status = 'processing' AND updated_at < now() - make_interval(secs => $3))
			  ORDER BY next_attempt_at LIMIT $2 FOR UPDATE SKIP LOCKED))
			RETURNING eo.id::text, eo.kind, eo.recipient, eo.payload, eo.attempts`, store, batch(e.Limit, outboxBatch), claimLife.Seconds())
		return err
	})
	return rows, err
}

// renew confirms a claim just before the send, and starts its life anew. A slow relay can keep a batch waiting longer than a
// claim lives; a row that another pass has taken since is that pass's to send.
func (e *Emails) renew(ctx context.Context, store string, c claimed) (ours bool, err error) {
	err = e.DB.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "UPDATE email_outbox SET updated_at = now() WHERE id = $1 AND status = 'processing' AND attempts = $2", c.id, c.attempts)
		ours = n > 0
		return err
	})
	return ours, err
}

// release gives rows back that were claimed and not tried. It does not count as an attempt.
func (e *Emails) release(ctx context.Context, store string, rows []emailRow) error {
	return e.DB.WithStore(context.WithoutCancel(ctx), store, func(ctx context.Context, tx *tenancy.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(ctx, "UPDATE email_outbox SET status = 'pending', attempts = attempts - 1, claimed_at = NULL, updated_at = now() WHERE id = $1 AND status = 'processing' AND attempts = $2", r.id, r.attempts); err != nil {
				return err
			}
		}
		return nil
	})
}

// finish records the outcome. gone says that this was the last attempt.
func (e *Emails) finish(ctx context.Context, store string, r emailRow, failure error) (gone, ours bool, err error) {
	err = e.DB.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		if failure == nil {
			n, err := tx.Exec(ctx, `UPDATE email_outbox SET status = 'sent', sent_at = now(), updated_at = now(), last_error = NULL, claimed_at = NULL
				WHERE id = $1 AND status = 'processing' AND attempts = $2`, r.id, r.attempts)
			ours = n > 0
			return err
		}
		text, status := failure.Error(), "pending"
		if gone = r.attempts >= outboxTries; gone {
			status = "dead"
		}
		n, err := tx.Exec(ctx, `UPDATE email_outbox SET last_error = $3, status = $4, next_attempt_at = now() + make_interval(secs => $5), updated_at = now(), claimed_at = NULL,
			first_failed_at = coalesce(first_failed_at, now()) WHERE id = $1 AND status = 'processing' AND attempts = $2`, r.id, r.attempts, text, status, outboxWait(r.attempts).Seconds())
		if ours = n > 0; err != nil || !ours || !gone {
			gone = gone && ours
			return err
		}
		// A mail that never arrives must not be silent: staff see the audit row, and an alerting endpoint gets the event.
		if err := effects.Audit(ctx, tx, "system:email-outbox", "email_outbox", r.id, "delivery_dead",
			map[string]any{"kind": r.kind, "recipient": r.recipient, "attempts": r.attempts, "lastError": text}); err != nil {
			return err
		}
		return events.Emit(ctx, tx, "email.dead", map[string]any{"id": r.id, "kind": r.kind, "recipient": r.recipient, "attempts": r.attempts, "lastError": text})
	})
	return gone, ours, err
}

// failureText is what staff read on the row. Errors of this package and package outbound are worded for that; what the
// network layer says is reworded, for it can carry the whole request.
func failureText(err error) string {
	var op *net.OpError
	var dns *net.DNSError
	var errno syscall.Errno
	if errors.As(err, &op) || errors.As(err, &dns) || errors.As(err, &errno) {
		return dialError(err).Error()
	}
	return err.Error()
}

func millis(d time.Duration) string { return fmt.Sprintf("%dms", int64(math.Round(float64(d)/1e6))) }
