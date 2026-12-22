// Package migrator applies the migration files, exactly as packages/api/src/scripts/migrate.ts does with drizzle-orm: the
// same hashes, the same journal table and rows, the same single transaction, under the same advisory lock and lock_timeout.
// Either engine can therefore continue where the other stopped.
//
// It opens its own owner connections, which is why the static rules let it import the driver, and why only the operator
// commands may import it: a serving process never applies DDL.
package migrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// LockKey is shared by every migration runner of both engines: ASCII "SRMIGR". It must not change.
	LockKey int64 = 0x53524d494752
	// LockTimeout bounds how long DDL waits for a table lock, so it cannot queue behind a long transaction and block every
	// request that then queues behind it.
	LockTimeout = 5 * time.Second
	pollEvery   = 2 * time.Second
	maxWait     = 15 * time.Minute

	breakpoint = "--> statement-breakpoint"

	createSchema  = `CREATE SCHEMA IF NOT EXISTS "drizzle"`
	createJournal = `CREATE TABLE IF NOT EXISTS "drizzle"."__drizzle_migrations" (id SERIAL PRIMARY KEY, hash text NOT NULL, created_at bigint)`
	lastJournal   = `select created_at from "drizzle"."__drizzle_migrations" order by created_at desc limit 1`
	addJournal    = `insert into "drizzle"."__drizzle_migrations" ("hash", "created_at") values($1, $2)`
)

// Options replaces the waiting times in tests. Zero values mean the production ones.
type Options struct {
	Log     func(string)
	Poll    time.Duration
	MaxWait time.Duration
}

// LockTimeoutError is DDL that could not get its table lock in time.
type LockTimeoutError struct{ Cause *pgconn.PgError }

func (e *LockTimeoutError) Error() string {
	return fmt.Sprintf("migration DDL could not get its lock within %ds (lock_timeout): another session holds a conflicting lock on the table. "+
		"Nothing was half-applied by this statement; find the blocker (pg_stat_activity / pg_locks), let it finish, and re-run the migration. Cause: %s",
		int(LockTimeout/time.Second), e.Cause.Message)
}

func (e *LockTimeoutError) Unwrap() error { return e.Cause }

func explain(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return &LockTimeoutError{pg}
	}
	return err
}

// Migration is one journal entry with its file.
type Migration struct {
	Tag        string
	When       int64
	Hash       string // sha256 of the whole file
	Statements []string
}

// ReadFiles is drizzle's readMigrationFiles.
func ReadFiles(dir string) ([]Migration, error) {
	raw, err := os.ReadFile(dir + "/meta/_journal.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("Can't find meta/_journal.json file")
	}
	if err != nil {
		return nil, err
	}
	var journal struct {
		Entries []struct {
			Tag  string `json:"tag"`
			When int64  `json:"when"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &journal); err != nil || journal.Entries == nil {
		return nil, fmt.Errorf("the migration journal in %s cannot be read", dir)
	}
	out := make([]Migration, 0, len(journal.Entries))
	for _, e := range journal.Entries {
		path := dir + "/" + e.Tag + ".sql"
		file, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("No file %s found in %s folder", path, dir)
		}
		sum := sha256.Sum256(file)
		out = append(out, Migration{Tag: e.Tag, When: e.When, Hash: hex.EncodeToString(sum[:]), Statements: strings.Split(string(file), breakpoint)})
	}
	return out, nil
}

// connect opens an owner connection with the run's session settings. As in the TypeScript runner, a setting written in
// the URL wins.
func connect(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("DATABASE_URL cannot be parsed") // the driver error can carry the password
	}
	var query url.Values
	if u, err := url.Parse(databaseURL); err == nil {
		query = u.Query()
	}
	if !query.Has("options") {
		cfg.RuntimeParams["options"] = "-c lock_timeout=" + strconv.FormatInt(LockTimeout.Milliseconds(), 10)
	}
	if !query.Has("application_name") {
		cfg.RuntimeParams["application_name"] = "sellright-migrate"
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func closeConn(c *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.Close(ctx)
}

// Run applies every migration of dir newer than the newest applied one. A second run waits for the first.
func Run(ctx context.Context, databaseURL, dir string, o Options) error {
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.Poll == 0 {
		o.Poll = pollEvery
	}
	if o.MaxWait == 0 {
		o.MaxWait = maxWait
	}
	lock, err := connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer closeConn(lock) // closing the session frees the lock whatever happened
	return explain(locked(ctx, lock, o, func() error { return apply(ctx, databaseURL, dir) }))
}

// locked runs fn while lock holds the advisory lock. It polls: a blocked pg_advisory_lock would itself be cut off by
// lock_timeout or statement_timeout.
func locked(ctx context.Context, lock *pgx.Conn, o Options, fn func() error) error {
	started := time.Now()
	announced := false
	for {
		var got bool
		if err := lock.QueryRow(ctx, "SELECT pg_try_advisory_lock($1::bigint)", LockKey).Scan(&got); err != nil {
			return err
		}
		if got {
			break
		}
		if !announced {
			o.Log("[migrate] another migration run holds the migration lock; waiting for it to finish")
			announced = true
		}
		if time.Since(started) >= o.MaxWait {
			return fmt.Errorf("timed out after %.0fs waiting for another migration run to release the migration lock (advisory key %d)",
				math.Round(o.MaxWait.Seconds()), LockKey)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(o.Poll):
		}
	}
	if announced {
		o.Log(fmt.Sprintf("[migrate] migration lock acquired after %dms", time.Since(started).Milliseconds()))
	}
	defer func() {
		if _, err := lock.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1::bigint)", LockKey); err != nil {
			o.Log(fmt.Sprintf("[migrate] could not release the migration lock explicitly (%s); closing the connection releases it", err))
		}
	}()
	return fn()
}

func apply(ctx context.Context, databaseURL, dir string) error {
	all, err := ReadFiles(dir)
	if err != nil {
		return err
	}
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer closeConn(conn)
	// Outside the transaction, as drizzle does it: a failed run leaves the empty journal behind.
	for _, sql := range []string{createSchema, createJournal} {
		if err := simple(ctx, conn, sql); err != nil {
			return err
		}
	}
	var last *int64
	err = conn.QueryRow(ctx, lastJournal).Scan(&last)
	none := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !none {
		return err
	}
	var newest int64 // a NULL created_at counts as 0, as Number(null) does
	if last != nil {
		newest = *last
	}
	// All pending migrations in one transaction. Closing the connection rolls back whatever did not commit.
	if err := simple(ctx, conn, "begin"); err != nil {
		return err
	}
	for _, m := range all {
		if !none && newest >= m.When {
			continue
		}
		for _, statement := range m.Statements {
			if err := simple(ctx, conn, statement); err != nil {
				return fmt.Errorf("migration %s: %w", m.Tag, err)
			}
		}
		if _, err := conn.Exec(ctx, addJournal, m.Hash, m.When); err != nil {
			return err
		}
	}
	return simple(ctx, conn, "commit")
}

// simple sends sql by the simple query protocol: a chunk between two breakpoints may hold several statements.
func simple(ctx context.Context, conn *pgx.Conn, sql string) error {
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}
