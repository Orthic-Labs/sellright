package tenancy

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Gauge is the state of one pool.
type Gauge struct {
	Max     int   `json:"max"`
	Total   int   `json:"total"`
	Idle    int   `json:"idle"`
	Waiting int64 `json:"waiting"`
	// LongWaits counts the callers that waited a second or more since the start.
	LongWaits int64 `json:"-"`
}

// Gauges returns every pool's state by its name: requests, jobs, locks, advisory.
func (db *DB) Gauges() map[string]Gauge {
	out := map[string]Gauge{}
	for name, p := range map[string]*pgxpool.Pool{"requests": db.requests, "jobs": db.jobs, "locks": db.locks, "advisory": db.advisory} {
		s := p.Stat()
		out[name] = Gauge{Max: int(s.MaxConns()), Total: int(s.TotalConns()), Idle: int(s.IdleConns()), Waiting: db.queues[p].waiting.Load(), LongWaits: db.queues[p].long.Load()}
	}
	return out
}

// Budget is the most connections this process can open, by use.
func (db *DB) Budget() (total int, parts map[string]int) {
	parts = map[string]int{"listener": 1}
	for name, g := range db.Gauges() {
		parts[name] = g.Max
	}
	for _, n := range parts {
		total += n
	}
	return total, parts
}

// ErrOverBudget says that the pools may open more connections than the process was given.
var ErrOverBudget = errors.New("this process can open more database connections than allowed; lower the pool sizes or raise the limit")

// CheckBudget compares the budget with what the server and the role allow, and with limit, the process's own share (0 for
// none). The error wraps ErrOverBudget and names what is exceeded.
func (db *DB) CheckBudget(ctx context.Context, limit int) error {
	total, _ := db.Budget()
	if limit > 0 && total > limit {
		return fmt.Errorf("%w: %d, PG_CONNECTION_BUDGET is %d", ErrOverBudget, total, limit)
	}
	ctx, cancel := context.WithTimeout(ctx, locksQueryTimeout)
	defer cancel()
	var most, reserved, role int
	if err := db.locks.QueryRow(ctx, `SELECT current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int,
		(SELECT rolconnlimit FROM pg_roles WHERE rolname = current_user)`).Scan(&most, &reserved, &role); err != nil {
		return err
	}
	if total > most-reserved {
		return fmt.Errorf("%w: %d, the server leaves %d", ErrOverBudget, total, most-reserved)
	}
	if role >= 0 && total > role {
		return fmt.Errorf("%w: %d, the role's limit is %d", ErrOverBudget, total, role)
	}
	return nil
}
