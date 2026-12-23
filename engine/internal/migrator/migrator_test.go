package migrator

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const fixtures = "testdata/drizzle"

// emptyDatabase creates a database of its own and returns the owner's URL of it.
func emptyDatabase(t *testing.T) string {
	t.Helper()
	owner := testdb.Owner(t)
	name := fmt.Sprintf("migrator_%d_test", rand.Uint32())
	if _, err := owner.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := owner.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	_, raw := testdb.Env(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func open(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	c, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func read(t *testing.T, url, sql string) []string {
	t.Helper()
	rows, err := open(t, url).Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func journal(t *testing.T, url string) []string {
	return read(t, url, `SELECT concat_ws(' ', id, hash, created_at) FROM drizzle.__drizzle_migrations ORDER BY id`)
}

func tables(t *testing.T, url string) []string {
	return read(t, url, `SELECT table_name || '.' || column_name FROM information_schema.columns WHERE table_schema = 'public' ORDER BY 1`)
}

// variant copies the fixtures, keeps the first n entries and appends one file per extra statement.
func variant(t *testing.T, n int, extra ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := ReadFiles(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	add := func(tag string, when int64, body []byte) {
		if err := os.WriteFile(filepath.Join(dir, tag+".sql"), body, 0o644); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, fmt.Sprintf(`{"tag":%q,"when":%d}`, tag, when))
	}
	for _, m := range files[:n] {
		add(m.Tag, m.When, []byte(strings.Join(m.Statements, breakpoint)))
	}
	for i, sql := range extra {
		add(fmt.Sprintf("9%03d_extra", i), int64(9000+i), []byte(sql))
	}
	if err := os.WriteFile(filepath.Join(dir, "meta", "_journal.json"), []byte(`{"entries":[`+strings.Join(entries, ",")+`]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// testdata/ts_journal.txt holds the rows the TypeScript migrator wrote for the same files.
func golden(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/ts_journal.txt")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestRowsAreThoseOfTheTypeScriptMigrator(t *testing.T) {
	for stop := range 4 {
		t.Run(fmt.Sprintf("stopped after %d", stop), func(t *testing.T) {
			db := emptyDatabase(t)
			if err := Run(t.Context(), db, variant(t, stop), Options{}); err != nil {
				t.Fatal(err)
			}
			if got := journal(t, db); !slices.Equal(got, golden(t)[:stop]) {
				t.Fatalf("after %d: %q", stop, got)
			}
			for range 2 { // the second run finds nothing to do
				if err := Run(t.Context(), db, fixtures, Options{}); err != nil {
					t.Fatal(err)
				}
				if got := journal(t, db); !slices.Equal(got, golden(t)) {
					t.Fatalf("journal %q, want %q", got, golden(t))
				}
			}
		})
	}
}

func TestAFailureLeavesTheDatabaseAsBefore(t *testing.T) {
	db := emptyDatabase(t)
	if err := Run(t.Context(), db, variant(t, 1), Options{}); err != nil {
		t.Fatal(err)
	}
	before, rows := tables(t, db), journal(t, db)
	err := Run(t.Context(), db, variant(t, 3, "CREATE TABLE half (x int);\nSELECT 1/0;"), Options{})
	if err == nil || !strings.Contains(err.Error(), "division by zero") {
		t.Fatalf("got %v", err)
	}
	if got := tables(t, db); !slices.Equal(got, before) || !slices.Equal(journal(t, db), rows) {
		t.Fatalf("changed: %q %q", got, journal(t, db))
	}
	if err := Run(t.Context(), db, fixtures, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := journal(t, db); len(got) != 3 {
		t.Fatalf("rerun: %q", got)
	}
}

func TestASecondRunWaitsForTheFirst(t *testing.T) {
	db := emptyDatabase(t)
	dir := variant(t, 3, "SELECT pg_sleep(1);")
	var mu sync.Mutex
	var said []string
	o := Options{Poll: 50 * time.Millisecond, Log: func(m string) { mu.Lock(); said = append(said, m); mu.Unlock() }}
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- Run(context.Background(), db, dir, o) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if len(said) != 2 || said[0] != "[migrate] another migration run holds the migration lock; waiting for it to finish" ||
		!strings.HasPrefix(said[1], "[migrate] migration lock acquired after ") {
		t.Fatalf("said %q", said)
	}
	if got := journal(t, db); len(got) != 4 {
		t.Fatalf("journal %q", got)
	}
}

func TestWaitingForTheLockEnds(t *testing.T) {
	db := emptyDatabase(t)
	if _, err := open(t, db).Exec(t.Context(), "SELECT pg_advisory_lock($1)", LockKey); err != nil {
		t.Fatal(err)
	}
	err := Run(t.Context(), db, fixtures, Options{Poll: 10 * time.Millisecond, MaxWait: 50 * time.Millisecond})
	if err == nil || !strings.HasPrefix(err.Error(), "timed out after 0s waiting for another migration run") {
		t.Fatalf("got %v", err)
	}
}

func TestDDLDoesNotQueueBehindALongTransaction(t *testing.T) {
	db := emptyDatabase(t)
	if err := Run(t.Context(), db, fixtures, Options{}); err != nil {
		t.Fatal(err)
	}
	reader := open(t, db)
	if _, err := reader.Exec(t.Context(), "BEGIN; LOCK TABLE a IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	err := Run(t.Context(), db, variant(t, 3, "ALTER TABLE a ADD COLUMN more int;"), Options{})
	var timeout *LockTimeoutError
	if !errors.As(err, &timeout) || !strings.HasPrefix(err.Error(), "migration DDL could not get its lock within 5s (lock_timeout)") {
		t.Fatalf("got %v", err)
	}
	if got := journal(t, db); len(got) != 3 {
		t.Fatalf("journal %q", got)
	}
}

// The engine's own migrations apply to an empty database, one row each, and a second run changes nothing.
func TestTheRealMigrations(t *testing.T) {
	const dir = "" // the migrations built into the binary
	db := emptyDatabase(t)
	files, err := ReadFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Run(t.Context(), db, dir, Options{}); err != nil {
			t.Fatal(err)
		}
		if got := journal(t, db); len(got) != len(files) {
			t.Fatalf("%d rows for %d migrations", len(got), len(files))
		}
	}
}
