package tenancy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// A lease lets one process at a time, of either engine, do a piece of background work. It is a row of scheduler_lease that
// the holder renews. Every transaction the work commits proves first that the lease is still held, so a process that was
// stalled or cut off can finish what it was doing without anything of it being kept.

const (
	leaseTerm    = 60 * time.Second // a holder that crashed keeps the others out for this long
	leaseRenewal = 15 * time.Second // three chances before the row can expire
)

// ErrLeaseLost says that work ran on after its lease had gone to somebody else. The transaction was rolled back.
var ErrLeaseLost = errors.New("the scheduler lease is no longer held; the transaction was rolled back")

// LeaseKey names the work. Legacy is the advisory lock with which an engine from before leases would hold the same work:
// the claim is refused while one does. It is a number, or, when Hashed, the text that was hashed to one.
type LeaseKey struct {
	Name, Legacy string
	Hashed       bool
}

type fence struct {
	name, token string
	lost        atomic.Bool
}

const fenceKey scopeKey = 2

func fences(ctx context.Context) []*fence {
	f, _ := ctx.Value(fenceKey).([]*fence)
	return f
}

// held is the last statement before COMMIT. FOR SHARE makes a competing claim wait for the commit, so the lease cannot
// change hands in between. clock_timestamp, because now() is when the transaction began.
func (f *fence) held(ctx context.Context, tx *Tx) error {
	if f.lost.Load() {
		return fmt.Errorf("%s: %w", f.name, ErrLeaseLost)
	}
	var one int
	err := tx.QueryRow(ctx, "SELECT 1 FROM scheduler_lease WHERE name = $1 AND token = $2 AND expires_at > clock_timestamp() FOR SHARE", f.name, f.token).Scan(&one)
	if NoRows(err) {
		f.lost.Store(true)
		return fmt.Errorf("%s: %w", f.name, ErrLeaseLost)
	}
	return err
}

// WithLease runs fn while this process holds the lease, and reports whether it did. When somebody else holds it, fn does
// not run: that holder does the work. fn's context ends when the lease is lost, and no transaction made with that context,
// or with one derived from it, can commit any more, not even after WithLease returned.
func (db *DB) WithLease(ctx context.Context, key LeaseKey, fn func(context.Context) error) (ran bool, err error) {
	host, _ := os.Hostname()
	f := &fence{name: key.Name}
	err = db.short(ctx, func(ctx context.Context, tx *Tx) error {
		err := tx.QueryRow(ctx, `WITH legacy AS (SELECT CASE WHEN $5::boolean THEN hashtextextended($4, 0) ELSE $4::bigint END AS k)
			INSERT INTO scheduler_lease AS l (name, token, holder, expires_at)
			SELECT $1, gen_random_uuid(), $2, now() + make_interval(secs => $3)
			WHERE NOT EXISTS (SELECT 1 FROM pg_locks, legacy WHERE locktype = 'advisory' AND objsubid = 1
			  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
			  AND classid = ((legacy.k >> 32) & 4294967295)::oid AND objid = (legacy.k & 4294967295)::oid)
			ON CONFLICT (name) DO UPDATE SET token = EXCLUDED.token, holder = EXCLUDED.holder, acquired_at = now(), expires_at = EXCLUDED.expires_at
			WHERE l.expires_at <= now() RETURNING l.token::text`, key.Name, fmt.Sprintf("%s:%d", host, os.Getpid()), db.leaseTerm.Seconds(), key.Legacy, key.Hashed).Scan(&f.token)
		if NoRows(err) {
			return nil
		}
		return err
	})
	if err != nil || f.token == "" {
		return false, err
	}
	work, stop := context.WithCancelCause(context.WithValue(ctx, fenceKey, append(append([]*fence(nil), fences(ctx)...), f)))
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		db.renew(work, f, stop)
	}()
	defer func() {
		stop(nil)
		<-renewed
		// Given back even when the caller was told to stop.
		free, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if e := db.short(free, func(ctx context.Context, tx *Tx) error {
			_, err := tx.Exec(ctx, "DELETE FROM scheduler_lease WHERE name = $1 AND token = $2", f.name, f.token)
			return err
		}); e != nil {
			db.log.Error("scheduler lease release failed (it expires on its own)", "err", e, "lease", f.name)
		}
	}()
	err = fn(work)
	if f.lost.Load() && !errors.Is(err, ErrLeaseLost) {
		err = errors.Join(fmt.Errorf("%s: %w", f.name, ErrLeaseLost), err)
	}
	return true, err
}

// renew extends the lease until ctx ends. When the row is gone, or no renewal has succeeded for a whole term, somebody
// else may be at work.
func (db *DB) renew(ctx context.Context, f *fence, stop context.CancelCauseFunc) {
	tick := time.NewTicker(db.leaseRenewal)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var n int64
		started := time.Now()
		err := db.short(ctx, func(ctx context.Context, tx *Tx) (err error) {
			n, err = tx.Exec(ctx, "UPDATE scheduler_lease SET expires_at = now() + make_interval(secs => $3) WHERE name = $1 AND token = $2 AND expires_at > clock_timestamp()", f.name, f.token, db.leaseTerm.Seconds())
			return err
		})
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && n > 0:
			last = started
		case err == nil || time.Since(last) > db.leaseTerm:
			f.lost.Store(true)
			db.log.Error("scheduler lease lost while the pass is still running; its further commits are refused", "lease", f.name)
			stop(ErrLeaseLost)
			return
		default:
			db.log.Error("scheduler lease renewal failed (retrying)", "err", err, "lease", f.name)
		}
	}
}

// short runs one small transaction on the locks pool. Only the lease uses it: it proves no lease and selects no store.
func (db *DB) short(ctx context.Context, fn func(context.Context, *Tx) error) error {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, fenceKey, nil), locksQueryTimeout)
	defer cancel()
	return db.inPool(ctx, db.locks, "", fn)
}
