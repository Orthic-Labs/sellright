package cache

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/manifest"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type step struct {
	Seed, Rows string
	Backoff    []float64
	Config     map[string]string
	Answers    []string
	Op         string
	Clear      bool
	SQL        []string
	Scope      *manifest.PurgeScope
	Slugs      []string
	URLs       []string
	Out        any
	Calls      []any
	Left       string
}

// edge stands in for Cloudflare. It gives the listed answers in turn, then agrees.
type edge struct {
	*httptest.Server
	mu      sync.Mutex
	answers []string
	calls   []any
}

func newEdge(t *testing.T) *edge {
	e := &edge{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body any
		_ = json.Unmarshal(raw, &body)
		e.mu.Lock()
		e.calls = append(e.calls, []any{r.URL.Path, r.Header.Get("Authorization"), body})
		mode := "ok"
		if len(e.answers) > 0 {
			mode, e.answers = e.answers[0], e.answers[1:]
		}
		e.mu.Unlock()
		switch mode {
		case "throw":
			panic(http.ErrAbortHandler)
		case "refuse":
			w.WriteHeader(http.StatusForbidden)
		case "text":
			_, _ = io.WriteString(w, "gateway")
			return
		}
		_, _ = io.WriteString(w, map[bool]string{true: `{"success":true}`, false: `{"success":false}`}[mode != "false"])
	}))
	t.Cleanup(e.Close)
	return e
}

var errUndo = errors.New("undo")

// Every step was run by the TypeScript engine (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	path := os.Getenv("ENGINE_CACHE_CORPUS")
	if path == "" {
		path = "testdata/cache.jsonl.gz"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	owner, db, e := testdb.Owner(t), testdb.Open(t, "4"), newEdge(t)
	exec := func(sql string) {
		if _, err := owner.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec("DELETE FROM edge_purge_pending") // the drain takes the rows of every store, and other packages' tests may have left some
	const store, slug = "cac4e000-0000-4000-8000-000000000001", "cache-shop"
	rows, steps, bad, calls := "", 0, 0, 0
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var s step
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		if s.Seed != "" {
			exec(s.Seed)
			rows = s.Rows
			continue
		}
		if s.Backoff != nil {
			for i, want := range s.Backoff {
				if got := retryAfter(i).Seconds(); got != want {
					t.Errorf("wait after %d failures: %v, want %v", i, got, want)
				}
			}
			continue
		}
		steps++
		c, err := New(ctx, db, ConfigFromLookup(func(k string) (string, bool) { v, ok := s.Config[k]; return v, ok }), slog.New(slog.DiscardHandler), Options{TestEndpoint: e.URL + "/client/v4", TestBackoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if s.Clear {
			exec("DELETE FROM edge_purge_pending")
		}
		for _, sql := range s.SQL {
			exec(sql)
		}
		e.mu.Lock()
		e.answers, e.calls = s.Answers, []any{}
		e.mu.Unlock()
		in := func(fn func(ctx context.Context, tx *tenancy.Tx) error) {
			if err := db.WithStore(ctx, store, fn); err != nil && !errors.Is(err, errUndo) {
				t.Fatal(err)
			}
		}
		var out any
		switch s.Op {
		case "afterPublish":
			// The publisher only learns whether the purge failed.
			out, s.Out = c.AfterPublish(ctx, slug, s.Scope), s.Out != "failed"
		case "detached":
			c.Detached(slug, s.Scope)
		case "blog":
			in(func(ctx context.Context, tx *tenancy.Tx) error { c.QueueBlog(ctx, tx, slug, s.Slugs...); return nil })
		case "collections":
			in(func(ctx context.Context, tx *tenancy.Tx) error {
				c.QueueCollections(ctx, tx, slug, s.Slugs...)
				return nil
			})
		case "config":
			in(func(ctx context.Context, tx *tenancy.Tx) error { c.QueueStoreConfig(ctx, tx, slug); return nil })
		case "lost":
			in(func(ctx context.Context, tx *tenancy.Tx) error { c.QueueStoreConfig(ctx, tx, "cache-none"); return nil })
		case "rollback":
			in(func(ctx context.Context, tx *tenancy.Tx) error {
				c.QueueStoreConfig(ctx, tx, slug)
				return errUndo
			})
		case "host":
			out = string(c.PurgeHost(ctx, slug))
		case "urls":
			out = c.PurgeURLs(ctx, slug, s.URLs)
		case "drain":
			d, err := c.Drain(ctx)
			if err != nil {
				t.Fatal(err)
			}
			out = map[string]any{"purged": float64(d.Purged), "retried": float64(d.Retried), "dead": float64(d.Dead)}
		case "standard":
			var list []any
			for _, u := range c.StandardURLs(slug) {
				list = append(list, u)
			}
			out = list
		case "configured":
			out = c.Configured(ctx, slug)
		default:
			t.Fatalf("unknown step %q", s.Op)
		}
		c.Wait()
		var left string
		if err := owner.QueryRow(ctx, rows).Scan(&left); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		got := e.calls
		e.mu.Unlock()
		calls += len(got)
		if s.Op == "drain" { // the database returns claimed rows in no order
			order := func(l []any) []string {
				texts := make([]string, len(l))
				for i, c := range l {
					b, _ := json.Marshal(c)
					texts[i] = string(b)
				}
				slices.Sort(texts)
				return texts
			}
			if slices.Equal(order(got), order(s.Calls)) {
				got = s.Calls
			}
		}
		if !reflect.DeepEqual(got, s.Calls) || !reflect.DeepEqual(out, s.Out) || left != s.Left {
			if bad++; bad <= 8 {
				t.Errorf("step %d %s %v answers %v\n out %v, want %v\ncalls %v\n want %v\n left %s\n want %s", steps, s.Op, s.Config, s.Answers, out, s.Out, got, s.Calls, left, s.Left)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if steps < 100 {
		t.Errorf("only %d steps", steps)
	}
	t.Logf("%d steps, %d calls to Cloudflare, %d mismatches", steps, calls, bad)
}

func TestTestEndpointStaysLocal(t *testing.T) {
	if _, err := New(context.Background(), testdb.Open(t, "1"), ConfigFromLookup(func(string) (string, bool) { return "", false }), slog.New(slog.DiscardHandler), Options{TestEndpoint: "https://api.cloudflare.com"}); err == nil {
		t.Error("a purge test could reach the real service")
	}
}

func TestTokenIsNotLogged(t *testing.T) {
	var log strings.Builder
	e := newEdge(t)
	e.answers = []string{"refuse", "throw", "refuse"}
	c, err := New(context.Background(), testdb.Open(t, "1"), Config{StorefrontURL: "https://a.example", Token: "very-secret", Zone: "z"}, slog.New(slog.NewTextHandler(&log, nil)), Options{TestEndpoint: e.URL, TestBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if out := c.PurgeHost(context.Background(), "s"); out != Failed {
		t.Errorf("outcome %s", out)
	}
	if strings.Contains(log.String(), "very-secret") || !strings.Contains(log.String(), "alert=cache_purge_failed") {
		t.Errorf("log: %s", log.String())
	}
}

// The pages of galleries are purged by their own addresses; with no gallery there is nothing to purge.
func TestQueueGalleries(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "2")
	id := testdb.Store(t, owner, "gallery-purge", "{}")
	c, err := New(t.Context(), db, Config{StorefrontURL: "https://a.example", Token: "t", Zone: "z"}, slog.New(slog.DiscardHandler), Options{TestEndpoint: newEdge(t).URL, TestBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = "g" + strconv.Itoa(i)
	}
	for _, x := range []struct {
		slugs []string
		want  string
	}{
		{nil, ""},
		{[]string{"day 1", "festival", "day 1"}, `/galleries/","https://a.example/sitemap-galleries.xml","https://a.example/sitemap.xml","https://a.example/galleries/day%201/","https://a.example/galleries/festival/"]`},
		{many, "verything"},
	} {
		if _, err := owner.Exec(t.Context(), "DELETE FROM edge_purge_pending WHERE store_id = $1", id); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
			c.QueueGalleries(ctx, tx, "gallery-purge", x.slugs...)
			// Before the commit: the purge that starts after it removes the row again.
			return tx.QueryRow(ctx, "SELECT coalesce(string_agg(to_jsonb(p)::text, ' '), '') FROM edge_purge_pending p WHERE store_id = $1", id).Scan(&got)
		}); err != nil {
			t.Fatal(err)
		}
		if got = strings.ReplaceAll(got, `", "`, `","`); (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%d galleries: %s", len(x.slugs), got)
		}
	}
}
