package tenancy

import (
	"context"
	"slices"
	"time"
)

// WithAdvisoryLocks serialises a short transaction → external call → short transaction workflow across every process
// sharing the database, without holding a transaction open during the external call. Keys are taken in lexical order
// on one dedicated connection, so "pay:" always precedes "refund:" and two workflows cannot deadlock.
//
// A workflow that runs past the alarm is reported and never released early: its gateway call may still be in flight,
// and releasing would let a second workflow act on the same money.
func (db *DB) WithAdvisoryLocks(ctx context.Context, keys []string, fn func(context.Context) error) (err error) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	conn, err := db.acquire(ctx, db.advisory)
	if err != nil {
		return err
	}
	var locked []string
	broken := false
	defer func() {
		rel, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		for _, k := range slices.Backward(locked) {
			if broken {
				break
			}
			if _, e := conn.Exec(rel, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", k); e != nil {
				broken = true
			}
		}
		if broken { // closing the session is what frees a lock whose state is unknown
			_ = conn.Hijack().Close(rel)
			return
		}
		conn.Release()
	}()
	for _, k := range keys {
		if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", k); err != nil {
			broken = true // an interrupted acquire may have succeeded on the server
			return err
		}
		locked = append(locked, k)
	}
	alarm := time.AfterFunc(db.alarm, func() {
		db.log.Error("advisory-locked workflow is still running past its alarm; locks stay held until it settles", "keys", keys)
	})
	defer alarm.Stop()
	return fn(ctx)
}
