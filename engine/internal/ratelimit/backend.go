// Package ratelimit is the sliding-window limiter of packages/api/src/auth/rate-limit*.ts. Buckets, keys, windows and the
// rate_limit_attempt rows are the same, so both engines spend one budget while traffic moves between them.
//
// Every method can fail, and a failure is an error, never an allowance: the caller refuses the request.
package ratelimit

import (
	"container/list"
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Backend stores attempts. Results are seconds until the caller may retry; 0 means allowed.
type Backend interface {
	// Check never records anything.
	Check(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error)
	// Consume records one attempt if the key is under its limit.
	Consume(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error)
	// RecordFailure records one attempt whatever the count.
	RecordFailure(ctx context.Context, bucket, key string, window time.Duration) error
	// Clear forgets the key.
	Clear(ctx context.Context, bucket, key string) error
}

func memoryKey(bucket, key string) string { return bucket + "\x00" + key }

// retrySeconds is how long until the oldest attempt leaves the window, at least one second.
func retrySeconds(oldest, now, windowMS int64) int {
	return max(1, int(math.Ceil(float64(windowMS-(now-oldest))/1000)))
}

// Memory keeps attempts in this process only: tests, and the explicit single-process choice.
type Memory struct {
	mu      sync.Mutex
	entries map[string]*entry
	now     func() time.Time
}

type entry struct {
	attempts []int64
	windowMS int64
}

func NewMemory() *Memory { return &Memory{entries: map[string]*entry{}, now: time.Now} }

func (e *entry) prune(now, windowMS int64) {
	e.attempts = slices.DeleteFunc(e.attempts, func(t int64) bool { return now-t >= windowMS })
}

func (e *entry) retry(now, windowMS int64, limit int) int {
	if len(e.attempts) < limit {
		return 0
	}
	if len(e.attempts) == 0 {
		return 1
	}
	return retrySeconds(e.attempts[0], now, windowMS)
}

func (m *Memory) Check(_ context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[memoryKey(bucket, key)]
	if e == nil {
		return 0, nil
	}
	now := m.now().UnixMilli()
	e.prune(now, window.Milliseconds())
	return e.retry(now, window.Milliseconds(), limit), nil
}

// record adds an attempt unless limit is reached; limit 0 means no limit.
func (m *Memory) record(bucket, key string, window time.Duration, limit int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, now := memoryKey(bucket, key), m.now().UnixMilli()
	e := m.entries[k]
	if e == nil {
		e = &entry{}
	}
	e.windowMS = max(e.windowMS, window.Milliseconds())
	e.prune(now, window.Milliseconds())
	if limit > 0 {
		if retry := e.retry(now, window.Milliseconds(), limit); retry > 0 {
			return retry
		}
	}
	e.attempts = append(e.attempts, now)
	m.entries[k] = e
	if len(m.entries) > 5000 {
		for k, e := range m.entries { // each by its own window: buckets mix minutes and days
			if e.prune(now, e.windowMS); len(e.attempts) == 0 {
				delete(m.entries, k)
			}
		}
	}
	return 0
}

func (m *Memory) Consume(_ context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	return m.record(bucket, key, window, max(limit, 1)), nil
}

func (m *Memory) RecordFailure(_ context.Context, bucket, key string, window time.Duration) error {
	m.record(bucket, key, window, 0)
	return nil
}

func (m *Memory) Clear(_ context.Context, bucket, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, memoryKey(bucket, key))
	return nil
}

// Database runs fn in one READ COMMITTED transaction with no store set. rate_limit_attempt is a global table without
// row-level security. auth.Database has the same method.
type Database interface {
	WithoutStore(ctx context.Context, fn func(context.Context, *tenancy.Tx) error) error
}

// Postgres shares attempts across every process of both engines.
type Postgres struct {
	db      Database
	tries   int
	backoff []time.Duration
	now     func() time.Time
}

func NewPostgres(db Database) *Postgres {
	const ms = time.Millisecond
	return &Postgres{db: db, tries: 6, backoff: []time.Duration{5 * ms, 10 * ms, 20 * ms, 40 * ms, 80 * ms}, now: time.Now}
}

func (p *Postgres) retry(oldest *time.Time, window time.Duration) int {
	if oldest == nil {
		return 1
	}
	return retrySeconds(oldest.UnixMilli(), p.now().UnixMilli(), window.Milliseconds())
}

func windowText(window time.Duration) string { return strconv.FormatInt(window.Milliseconds(), 10) }

const checkSQL = `SELECT count(*)::int AS n, min(attempted_at) AS oldest FROM rate_limit_attempt
 WHERE bucket = $1 AND key = $2 AND attempted_at >= now() - ($3 || ' milliseconds')::interval`

func (p *Postgres) Check(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	var n int
	var oldest *time.Time
	err := p.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, checkSQL, bucket, key, windowText(window)).Scan(&n, &oldest)
	})
	if err != nil {
		return 0, err
	}
	if n < limit {
		return 0, nil
	}
	return p.retry(oldest, window), nil
}

// The lock name is shared with the TypeScript engine: it is what makes the two of them count one after the other.
const consumeLockSQL = "SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0)) AS got"

// consumeSQL takes its snapshot after the lock is held, so a burst cannot all see the count below the limit.
const consumeSQL = `WITH pruned AS (
  DELETE FROM rate_limit_attempt
   WHERE bucket = $1 AND key = $2 AND attempted_at < now() - ($3 || ' milliseconds')::interval
), cur AS (
  SELECT count(*)::int AS n, min(attempted_at) AS oldest
    FROM rate_limit_attempt
   WHERE bucket = $1 AND key = $2 AND attempted_at >= now() - ($3 || ' milliseconds')::interval
), ins AS (
  INSERT INTO rate_limit_attempt (bucket, key) SELECT $1, $2 FROM cur WHERE cur.n < $4::int RETURNING 1
)
SELECT cur.oldest, EXISTS (SELECT 1 FROM ins) AS admitted FROM cur`

// Consume never waits for the lock while holding a connection: a burst on one key would drain the request pool. It backs
// off without one, and after the last try refuses. Only a burst on a single key gets that far.
func (p *Postgres) Consume(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	for i := range p.tries {
		var got, admitted bool
		var oldest *time.Time
		err := p.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			if err := tx.QueryRow(ctx, consumeLockSQL, "rate:"+bucket+":"+key).Scan(&got); err != nil || !got {
				return err
			}
			return tx.QueryRow(ctx, consumeSQL, bucket, key, windowText(window), limit).Scan(&oldest, &admitted)
		})
		switch {
		case err != nil:
			return 0, err
		case got && admitted:
			return 0, nil
		case got:
			return p.retry(oldest, window), nil
		}
		if i < p.tries-1 {
			base := p.backoff[min(i, len(p.backoff)-1)]
			t := time.NewTimer(base + rand.N(base+time.Millisecond))
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return 0, ctx.Err()
			}
		}
	}
	return 1, nil
}

const recordSQL = `WITH pruned AS (
  DELETE FROM rate_limit_attempt WHERE bucket = $1 AND key = $2 AND attempted_at < now() - ($3 || ' milliseconds')::interval
) INSERT INTO rate_limit_attempt (bucket, key) VALUES ($1, $2)`

func (p *Postgres) RecordFailure(ctx context.Context, bucket, key string, window time.Duration) error {
	return p.exec(ctx, recordSQL, bucket, key, windowText(window))
}

func (p *Postgres) Clear(ctx context.Context, bucket, key string) error {
	return p.exec(ctx, "DELETE FROM rate_limit_attempt WHERE bucket = $1 AND key = $2", bucket, key)
}

func (p *Postgres) exec(ctx context.Context, sql string, args ...any) error {
	return p.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

const (
	fastDenyEntries = 10_000
	fastDenyMax     = 10 * time.Second
)

// FastDeny remembers recent refusals of a shared backend, so a flood on a spent key costs no database work. It can only
// refuse: every allowance still comes from the backend. A key cleared by another process stays refused here for at most
// ten seconds.
type FastDeny struct {
	inner   Backend
	mu      sync.Mutex
	entries map[string]*list.Element
	order   *list.List // oldest first
	now     func() time.Time
}

type denied struct {
	key   string
	until int64
}

func NewFastDeny(inner Backend) *FastDeny {
	return &FastDeny{inner: inner, entries: map[string]*list.Element{}, order: list.New(), now: time.Now}
}

func (f *FastDeny) cached(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	el := f.entries[k]
	if el == nil {
		return 0
	}
	left := el.Value.(denied).until - f.now().UnixMilli()
	if left <= 0 {
		f.drop(k)
		return 0
	}
	return int((left + 999) / 1000)
}

func (f *FastDeny) drop(k string) {
	if el := f.entries[k]; el != nil {
		f.order.Remove(el)
		delete(f.entries, k)
	}
}

func (f *FastDeny) remember(k string, retry int) {
	if retry <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drop(k)
	f.entries[k] = f.order.PushBack(denied{k, f.now().UnixMilli() + min(int64(retry)*1000, fastDenyMax.Milliseconds())})
	for f.order.Len() > fastDenyEntries {
		f.drop(f.order.Front().Value.(denied).key)
	}
}

func (f *FastDeny) through(k string, ask func() (int, error)) (int, error) {
	if hit := f.cached(k); hit > 0 {
		return hit, nil
	}
	retry, err := ask()
	if err == nil {
		f.remember(k, retry)
	}
	return retry, err
}

func (f *FastDeny) Check(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	return f.through(memoryKey(bucket, key), func() (int, error) { return f.inner.Check(ctx, bucket, key, window, limit) })
}

func (f *FastDeny) Consume(ctx context.Context, bucket, key string, window time.Duration, limit int) (int, error) {
	return f.through(memoryKey(bucket, key), func() (int, error) { return f.inner.Consume(ctx, bucket, key, window, limit) })
}

func (f *FastDeny) RecordFailure(ctx context.Context, bucket, key string, window time.Duration) error {
	return f.inner.RecordFailure(ctx, bucket, key, window)
}

func (f *FastDeny) Clear(ctx context.Context, bucket, key string) error {
	f.mu.Lock()
	f.drop(memoryKey(bucket, key))
	f.mu.Unlock()
	return f.inner.Clear(ctx, bucket, key)
}
