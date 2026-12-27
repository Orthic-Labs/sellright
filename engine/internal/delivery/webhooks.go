package delivery

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	webhookTries   = 6
	webhookWindow  = 40 * time.Second // after this a pass starts no further delivery
	webhookTimeout = 10 * time.Second
	webhookTx      = 2 * time.Second
	webhookLost    = 2 * time.Minute // a claim this old belongs to a process that ended: the longest delivery takes 14 seconds
	webhookWorkers = 2
)

func webhookWait(attempts int) time.Duration {
	waits := [...]time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}
	return waits[min(max(attempts, 1), len(waits))-1]
}

// Sender sends to an address an operator typed; *outbound.Client does it safely.
type Sender interface {
	Do(ctx context.Context, r outbound.Request) (*outbound.Response, error)
}

// Webhooks delivers events to the endpoints of merchants.
type Webhooks struct {
	DB    *tenancy.DB
	Send  Sender
	Log   *slog.Logger
	Limit int // per store and pass; 0 is 50
}

type webhookRow struct {
	claimed
	topic, payload, url, secret string
}

type webhookStore struct {
	id     string
	cutoff time.Time
	tried  int
}

// Pass delivers what is due. Two workers take the stores in turn, one delivery at a time, so that a slow endpoint holds up
// its own store and nobody else's. A delivery that fails is not due again within the pass.
func (w *Webhooks) Pass(ctx context.Context) (delivered, dead int, err error) {
	deadline := time.Now().Add(webhookWindow)
	var queue []webhookStore
	turn := 0
	err = w.tx(ctx, "", func(ctx context.Context, tx *tenancy.Tx) (err error) {
		queue, err = collect(ctx, tx, func(scan func(...any) error) (s webhookStore, err error) { return s, scan(&s.id, &s.cutoff, &turn) },
			"SELECT id::text, statement_timestamp(), floor(extract(epoch FROM statement_timestamp()) / 60)::integer FROM store ORDER BY id")
		return err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("webhook delivery pass failed: %w", err)
	}
	if len(queue) > 0 { // each minute another store comes first
		turn %= len(queue)
		queue = append(queue[turn:len(queue):len(queue)], queue[:turn]...)
	}
	limit := batch(w.Limit, outboxBatch)
	var mu sync.Mutex
	var failures []error
	work := func() {
		for ctx.Err() == nil && time.Now().Before(deadline) {
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				return
			}
			s := queue[0]
			queue = queue[1:]
			mu.Unlock()
			tried, ok, last, err := w.next(ctx, s, deadline)
			mu.Lock()
			switch {
			case err != nil:
				failures = append(failures, err) // this store sits the rest of the pass out
			case tried:
				if ok {
					delivered++
				} else if last {
					dead++
				}
				if s.tried++; s.tried < limit {
					queue = append(queue, s)
				}
			}
			mu.Unlock()
		}
	}
	var workers sync.WaitGroup
	for range webhookWorkers {
		workers.Go(work)
	}
	workers.Wait()
	if len(failures) > 0 {
		return delivered, dead, fmt.Errorf("webhook delivery pass failed: %w", errors.Join(failures...))
	}
	return delivered, dead, nil
}

// tx is a short transaction that gives up rather than wait: a stuck row must not hold the pass.
func (w *Webhooks) tx(ctx context.Context, store string, fn func(context.Context, *tenancy.Tx) error) error {
	ctx, cancel := context.WithTimeoutCause(ctx, webhookTx, fmt.Errorf("Store transaction timed out after %s", millis(webhookTx)))
	defer cancel()
	limited := func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('statement_timeout', '1000', true), set_config('lock_timeout', '250', true)"); err != nil {
			return err
		}
		return fn(ctx, tx)
	}
	if store == "" {
		return w.DB.WithoutStore(ctx, limited)
	}
	return w.DB.WithStore(ctx, store, limited)
}

func (w *Webhooks) next(ctx context.Context, s webhookStore, deadline time.Time) (tried, ok, last bool, err error) {
	var due []webhookRow
	err = w.tx(ctx, s.id, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if !time.Now().Before(deadline) { // the connection may have taken the rest of the window
			return nil
		}
		due, err = collect(ctx, tx, func(scan func(...any) error) (r webhookRow, err error) {
			return r, scan(&r.id, &r.topic, &r.payload, &r.url, &r.secret, &r.attempts)
		}, `UPDATE webhook_delivery wd SET status = 'processing', attempts = wd.attempts + 1, claimed_at = now(), updated_at = now()
			FROM webhook_endpoint we
			WHERE we.id = wd.endpoint_id AND wd.store_id = $1 AND we.store_id = $1 AND wd.id = ANY(ARRAY(
			  SELECT id FROM webhook_delivery WHERE store_id = $1 AND (status = 'pending' AND next_attempt_at <= $2
			    OR status = 'processing' AND claimed_at < $2::timestamptz - make_interval(secs => $3))
			  ORDER BY next_attempt_at, id LIMIT 1 FOR UPDATE SKIP LOCKED))
			RETURNING wd.id::text, wd.topic, wd.payload::text, we.url, we.secret, wd.attempts`, s.id, s.cutoff, webhookLost.Seconds())
		return err
	})
	if err != nil || len(due) == 0 {
		return false, false, false, err
	}
	d := due[0]
	// The delivery in hand is finished even when the pass is told to stop.
	ctx = context.WithoutCancel(ctx)
	failure := w.post(ctx, d)
	last = failure != nil && d.attempts >= webhookTries
	err = w.tx(ctx, s.id, func(ctx context.Context, tx *tenancy.Tx) error {
		if failure == nil {
			_, err := tx.Exec(ctx, `UPDATE webhook_delivery SET status = 'delivered', delivered_at = now(), claimed_at = NULL, updated_at = now()
				WHERE store_id = $1 AND id = $2 AND status = 'processing' AND attempts = $3`, s.id, d.id, d.attempts)
			return err
		}
		status := "pending"
		if last {
			status = "failed"
		}
		_, err := tx.Exec(ctx, `UPDATE webhook_delivery SET last_error = $4, status = $5, next_attempt_at = now() + make_interval(secs => $6), claimed_at = NULL,
			first_failed_at = coalesce(first_failed_at, now()), updated_at = now()
			WHERE store_id = $1 AND id = $2 AND status = 'processing' AND attempts = $3`, s.id, d.id, d.attempts, failureText(failure), status, webhookWait(d.attempts).Seconds())
		return err
	})
	if err == nil {
		w.Log.Info("webhooks attempted", "storeId", s.id, "attempted", s.tried+1)
	}
	return true, failure == nil, last, err
}

var errWebhookTimeout = errors.New("The operation was aborted due to timeout")

func (w *Webhooks) post(ctx context.Context, d webhookRow) error {
	body, err := webhookBody(d.id, d.topic, d.payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, webhookTimeout, errWebhookTimeout)
	defer cancel()
	res, err := w.Send.Do(ctx, outbound.Request{Method: http.MethodPost, URL: d.url, Body: body, Header: http.Header{
		"Content-Type": {"application/json"}, "X-Sr-Topic": {d.topic}, "X-Sr-Signature": {signature(d.secret, body)}}})
	if err != nil {
		return err
	}
	if res.Status < 200 || res.Status > 299 {
		return fmt.Errorf("HTTP %d", res.Status)
	}
	return nil
}

// webhookBody is what the receiver gets and what is signed. id is the same for every attempt of one delivery.
func webhookBody(id, topic, payload string) ([]byte, error) {
	canonical, err := jsval.Canonical(&payload)
	if err != nil {
		return nil, err
	}
	return jsonx.Marshal(struct {
		ID      string          `json:"id"`
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
	}{id, topic, canonical})
}

// signature is the hex HMAC-SHA256 of the body under the endpoint's secret.
func signature(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}
