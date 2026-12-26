// Package tenancy owns every database connection. No other package can reach a pool: the pools are unexported, and the
// only way to run store-scoped SQL is WithStore, which sets app.current_store for exactly one transaction so row-level
// security confines it to that store.
package tenancy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
)

const (
	// DefaultStoreTxTimeout is just past the 30 s cluster statement_timeout, so a hung socket cannot hold a pooled
	// connection until TCP keepalive gives up.
	DefaultStoreTxTimeout = 35 * time.Second
	locksQueryTimeout     = 3 * time.Second
	rollbackTimeout       = 5 * time.Second
)

// DB holds the engine's four pools, each with a fixed budget so no workload can take a connection another one needs.
type DB struct {
	requests *pgxpool.Pool
	jobs     *pgxpool.Pool
	locks    *pgxpool.Pool // single short statements only: lease claims, readiness probe
	advisory *pgxpool.Pool // session advisory locks held across gateway calls
	connWait time.Duration
	alarm    time.Duration
	log      *slog.Logger

	queues                  map[*pgxpool.Pool]*queue // the map never changes
	listener                *pgx.ConnConfig
	leaseTerm, leaseRenewal time.Duration
}

// ErrPoolBusy reports that no pooled connection freed up in time. The request is fine; the database is busy.
var ErrPoolBusy = errors.New("database pool busy")

// Open creates the pools. It does not verify the role or the schema; see AssertUnprivileged and package migrations.
func Open(ctx context.Context, c config.Config, log *slog.Logger) (*DB, error) {
	db := &DB{connWait: c.PoolConnTimeout, alarm: c.AdvisoryAlarm, log: log, queues: map[*pgxpool.Pool]*queue{}, leaseTerm: leaseTerm, leaseRenewal: leaseRenewal}
	open := func(use, name string, max int, params map[string]string) (*pgxpool.Pool, error) {
		pc, err := pgxpool.ParseConfig(c.DatabaseURL)
		if err != nil {
			return nil, errors.New("DATABASE_URL cannot be parsed") // the driver error can carry the password
		}
		pc.MaxConns = int32(max)
		pc.MinConns = 0
		pc.MaxConnIdleTime = c.PoolIdleTimeout
		pc.ConnConfig.ConnectTimeout = c.PoolConnTimeout
		pc.ConnConfig.RuntimeParams["application_name"] = name
		for k, v := range params {
			pc.ConnConfig.RuntimeParams[k] = v
		}
		if db.listener == nil {
			db.listener = pc.ConnConfig.Copy()
			db.listener.RuntimeParams["application_name"] = c.AppName + "-listen"
		}
		p, err := pgxpool.NewWithConfig(ctx, pc)
		if err == nil {
			db.queues[p] = &queue{name: use}
		}
		return p, err
	}
	var err error
	if db.requests, err = open("requests", c.AppName, c.PoolMax, nil); err == nil {
		db.jobs, err = open("jobs", c.AppName+"-jobs", c.JobsMax(), map[string]string{"statement_timeout": "120000"})
	}
	if err == nil {
		db.locks, err = open("locks", c.AppName+"-lease", c.LocksPoolMax, nil)
	}
	if err == nil {
		db.advisory, err = open("advisory", c.AppName+"-locks", c.AdvisoryMax(), map[string]string{
			"statement_timeout": "30000", "lock_timeout": strconv.FormatInt(c.AdvisoryLockWait.Milliseconds(), 10)})
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Close closes every pool that was opened.
func (db *DB) Close() {
	for _, p := range []*pgxpool.Pool{db.requests, db.jobs, db.locks, db.advisory} {
		if p != nil {
			p.Close()
		}
	}
}

// Ping is the readiness probe. It runs on the locks pool so it neither queues behind shoppers nor takes a connection
// from them.
func (db *DB) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, locksQueryTimeout)
	defer cancel()
	var one int
	return db.locks.QueryRow(ctx, "SELECT 1").Scan(&one)
}

// AssertUnprivileged refuses a superuser or BYPASSRLS role: both ignore even FORCE ROW LEVEL SECURITY and silently
// void tenant isolation.
func (db *DB) AssertUnprivileged(ctx context.Context) error {
	var super, bypass bool
	if err := db.requests.QueryRow(ctx, "SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user").Scan(&super, &bypass); err != nil {
		return fmt.Errorf("reading the runtime role: %w", err)
	}
	if super || bypass {
		return fmt.Errorf("refusing to serve as a privileged Postgres role (rolsuper=%t, rolbypassrls=%t): point DATABASE_URL at the NOSUPERUSER NOBYPASSRLS app role", super, bypass)
	}
	return nil
}

type scopeKey int

const jobScopeKey scopeKey = 1

// JobScope marks ctx as background work: its store transactions use the jobs pool, so a job never queues ahead of a
// shopper, and are bounded by the pass deadline instead of the request default.
func JobScope(ctx context.Context) context.Context { return context.WithValue(ctx, jobScopeKey, true) }

func inJobScope(ctx context.Context) bool { v, _ := ctx.Value(jobScopeKey).(bool); return v }

// Tx is a store-scoped transaction. It exposes no Commit, no Rollback and no connection, so a handler cannot end the
// transaction early or keep using it after WithStore returns.
type Tx struct {
	tx      pgx.Tx
	storeID string
	after   []func()
}

func (t *Tx) StoreID() string { return t.storeID }

func (t *Tx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, args...)
}
func (t *Tx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, args...)
}
func (t *Tx) Exec(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := t.tx.Exec(ctx, sql, args...)
	return tag.RowsAffected(), err
}

// AfterCommit registers work that runs once, after a successful commit, and never after a rollback.
func (t *Tx) AfterCommit(fn func()) { t.after = append(t.after, fn) }

// Savepoint runs fn in a nested transaction: an error undoes fn's writes and leaves the outer transaction usable.
// After-commit work registered inside a savepoint that rolls back is dropped with it.
func (t *Tx) Savepoint(ctx context.Context, fn func(*Tx) error) error {
	inner := &Tx{storeID: t.storeID}
	err := pgx.BeginFunc(ctx, t.tx, func(sp pgx.Tx) error { inner.tx = sp; return fn(inner) })
	if err == nil {
		t.after = append(t.after, inner.after...)
	}
	return err
}

// WithoutStore runs fn in one transaction with no store selected. It is for the tables that belong to no store (sessions,
// staff accounts, the store registry, rate-limit counters). Row-level security still applies: with no store selected
// every store-scoped table reads as empty and refuses writes, so this cannot be used to reach across tenants.
func (db *DB) WithoutStore(ctx context.Context, fn func(context.Context, *Tx) error) error {
	return db.inTx(ctx, "", fn)
}

// WithStore runs fn in one transaction scoped to storeID. The setting is transaction-local, so the pooled connection
// carries nothing over to the next tenant.
func (db *DB) WithStore(ctx context.Context, storeID string, fn func(context.Context, *Tx) error) error {
	if storeID == "" { // an empty id would quietly select no store instead of failing
		return errors.New("tenancy: WithStore needs a store id")
	}
	return db.inTx(ctx, storeID, fn)
}

func (db *DB) inTx(ctx context.Context, storeID string, fn func(context.Context, *Tx) error) error {
	pool := db.requests
	if inJobScope(ctx) {
		pool = db.jobs
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultStoreTxTimeout)
		defer cancel()
	}
	return db.inPool(ctx, pool, storeID, fn)
}

func (db *DB) inPool(ctx context.Context, pool *pgxpool.Pool, storeID string, fn func(context.Context, *Tx) error) error {
	conn, err := db.acquire(ctx, pool)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	t := &Tx{tx: tx, storeID: storeID}
	done := false
	defer func() {
		if !done { // error or panic: a rollback that fails leaves the connection broken and the pool discards it
			rb, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			defer cancel()
			_ = tx.Rollback(rb)
		}
	}()
	if _, err = tx.Exec(ctx, "SELECT set_config('app.current_store', $1, true)", storeID); err != nil {
		return err
	}
	if err = fn(ctx, t); err != nil {
		return err
	}
	for _, f := range fences(ctx) {
		if err = f.held(ctx, t); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	done = true
	for _, after := range t.after {
		after()
	}
	return nil
}

const (
	longWait     = time.Second // for a connection; the statement itself takes milliseconds
	warningEvery = time.Minute
)

// queue is who waits, and has waited, for a connection of one pool.
type queue struct {
	name    string
	waiting atomic.Int64 // callers without a connection yet
	long    atomic.Int64 // callers that waited longWait or more, since the start
	warned  atomic.Int64 // when the log last said so, in Unix nanoseconds
}

// waited counts a long wait and tells the log, at most once in warningEvery for a pool. A caller that went away by itself counts, but is
// no reason for a warning.
func (db *DB) waited(q *queue, d time.Duration, stayed bool) {
	if d < longWait {
		return
	}
	n, now, last := q.long.Add(1), time.Now().UnixNano(), q.warned.Load()
	if stayed && now-last >= int64(warningEvery) && q.warned.CompareAndSwap(last, now) {
		db.log.Warn("requests wait for a database connection: this pool is too small for the load, or something holds its connections", "alert", "db_pool_wait",
			"pool", q.name, "waited_ms", d.Milliseconds(), "waiting", q.waiting.Load(), "long_waits_since_start", n)
	}
}

func (db *DB) acquire(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, error) {
	wait := ctx
	if db.connWait > 0 {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, db.connWait)
		defer cancel()
	}
	q, started := db.queues[pool], time.Now()
	q.waiting.Add(1)
	conn, err := pool.Acquire(wait)
	q.waiting.Add(-1)
	db.waited(q, time.Since(started), ctx.Err() == nil)
	if err == nil {
		return conn, nil
	}
	var pgErr *pgconn.PgError
	// A new connection has the same time limit as the wait for one, so either may end first.
	if (ctx.Err() == nil && (wait.Err() != nil || pgconn.Timeout(err))) || (errors.As(err, &pgErr) && pgErr.Code == "53300") {
		return nil, fmt.Errorf("%w: %w", ErrPoolBusy, err)
	}
	return nil, err
}
