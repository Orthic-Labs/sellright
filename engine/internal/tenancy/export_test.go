package tenancy

import (
	"context"
	"time"
)

// SetLeaseTiming shortens the lease of one test's database.
func (db *DB) SetLeaseTiming(term, renewal time.Duration) {
	db.leaseTerm, db.leaseRenewal = term, renewal
}

// TakeLocksPool takes every connection of the locks pool until the returned function is called.
func (db *DB) TakeLocksPool(ctx context.Context) (func(), error) {
	var held []func()
	free := func() {
		for _, f := range held {
			f()
		}
	}
	for range db.locks.Config().MaxConns {
		c, err := db.locks.Acquire(ctx)
		if err != nil {
			free()
			return nil, err
		}
		held = append(held, c.Release)
	}
	return free, nil
}
