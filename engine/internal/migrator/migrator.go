// Package migrator applies the migration files the way drizzle-orm did for the first engine: the same hashes, journal table
// and rows, one transaction, under an advisory lock and a lock_timeout. A database made by either continues here.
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
	"io/fs"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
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

// ReadFiles is drizzle's readMigrationFiles. An empty dir means the migrations built into this binary.
func ReadFiles(dir string) ([]Migration, error) {
	files := migrations.Files(dir)
	raw, err := fs.ReadFile(files, "meta/_journal.json")
	if errors.Is(err, fs.ErrNotExist) {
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
		return nil, fmt.Errorf("the migration journal in %s cannot be read", migrations.Source(dir))
	}
	out := make([]Migration, 0, len(journal.Entries))
	for _, e := range journal.Entries {
		file, err := fs.ReadFile(files, e.Tag+".sql")
		if err != nil {
			return nil, fmt.Errorf("No file %s.sql found in %s", e.Tag, migrations.Source(dir))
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
	_, err := RunTracks(ctx, databaseURL, []migrations.Track{{Name: "engine", Dir: dir, Schema: migrations.Schema, Table: migrations.Table}}, o)
	return err
}

// Applied is what a run did to one track: the tags that were pending when it began.
type Applied struct {
	Track   migrations.Track
	Pending []string
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// RunTracks applies each track in turn under one lock, each in a transaction of its own.
func RunTracks(ctx context.Context, databaseURL string, tracks []migrations.Track, o Options) ([]Applied, error) {
	seen := map[string]bool{}
	for _, t := range tracks {
		if !identifier.MatchString(t.Schema) || !identifier.MatchString(t.Table) {
			return nil, fmt.Errorf("invalid journal identifier of the migration track %s", t.Name)
		}
		if seen[t.Schema+"."+t.Table] {
			return nil, fmt.Errorf("two migration tracks share the journal table %s.%s", t.Schema, t.Table)
		}
		seen[t.Schema+"."+t.Table] = true
	}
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
		return nil, err
	}
	defer closeConn(lock) // closing the session frees the lock whatever happened
	var done []Applied
	err = locked(ctx, lock, o, func() error {
		for _, t := range tracks {
			pending, err := apply(ctx, databaseURL, t)
			if err != nil {
				return err
			}
			done = append(done, Applied{t, pending})
		}
		return nil
	})
	return done, explain(err)
}

// LedgerRows reports the rows of a journal table that a database has instead of the expected one: 0 when the expected
// table exists or the other does not.
func LedgerRows(ctx context.Context, databaseURL string, expected, other migrations.Track) (int64, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return 0, err
	}
	defer closeConn(conn)
	var has, had bool
	name := func(t migrations.Track) string { return pgx.Identifier{t.Schema, t.Table}.Sanitize() }
	if err := conn.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL", name(expected), name(other)).Scan(&has, &had); err != nil || has || !had {
		return 0, err
	}
	var n int64
	err = conn.QueryRow(ctx, "SELECT count(*) FROM "+name(other)).Scan(&n)
	return n, err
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

func apply(ctx context.Context, databaseURL string, t migrations.Track) (pending []string, err error) {
	all, err := ReadFiles(t.Dir)
	if err != nil {
		return nil, err
	}
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	// Outside the transaction, as drizzle does it: a failed run leaves the empty journal behind.
	schema, journal := pgx.Identifier{t.Schema}.Sanitize(), pgx.Identifier{t.Schema, t.Table}.Sanitize()
	for _, sql := range []string{
		"CREATE SCHEMA IF NOT EXISTS " + schema,
		"CREATE TABLE IF NOT EXISTS " + journal + " (id SERIAL PRIMARY KEY, hash text NOT NULL, created_at bigint)",
	} {
		if err := simple(ctx, conn, sql); err != nil {
			return nil, err
		}
	}
	var last *int64
	err = conn.QueryRow(ctx, "select created_at from "+journal+" order by created_at desc limit 1").Scan(&last)
	none := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !none {
		return nil, err
	}
	var newest int64 // a NULL created_at counts as 0, as Number(null) does
	if last != nil {
		newest = *last
	}
	// All pending migrations in one transaction. Closing the connection rolls back whatever did not commit.
	if err := simple(ctx, conn, "begin"); err != nil {
		return nil, err
	}
	for _, m := range all {
		if !none && newest >= m.When {
			continue
		}
		pending = append(pending, m.Tag)
		for _, statement := range m.Statements {
			if err := simple(ctx, conn, statement); err != nil {
				return nil, fmt.Errorf("migration %s: %w", m.Tag, err)
			}
		}
		if _, err := conn.Exec(ctx, "insert into "+journal+` ("hash", "created_at") values($1, $2)`, m.Hash, m.When); err != nil {
			return nil, err
		}
	}
	return pending, simple(ctx, conn, "commit")
}

// simple sends sql by the simple query protocol: a chunk between two breakpoints may hold several statements.
func simple(ctx context.Context, conn *pgx.Conn, sql string) error {
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}
