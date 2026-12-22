package manifest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// purges records what would be sent to the edge, as the TypeScript engine words it.
type purges struct {
	mu       sync.Mutex
	sent     []any
	detached []*PurgeScope
	fail     atomic.Bool
}

func (p *purges) AfterPublish(_ context.Context, _ string, s *PurgeScope) bool {
	const base = "https://store.example.com"
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail.Load() {
		return false
	}
	if s == nil {
		p.sent = append(p.sent, map[string]any{"hosts": []any{"store.example.com"}})
		return true
	}
	urls := []string{base + "/", base + "/shop/", base + "/sitemap.xml", base + "/sitemap-products.xml"}
	for _, path := range s.ProductPaths {
		urls = append(urls, base+path)
	}
	if len(s.CollectionSlugs) > 0 {
		urls = append(urls, base+"/sitemap-collections.xml")
	}
	for _, slug := range s.CollectionSlugs {
		urls = append(urls, base+content.CollectionPath(slug))
	}
	list := []any{}
	for _, u := range urls {
		if !slices.Contains(list, any(u)) {
			list = append(list, u)
		}
	}
	p.sent = append(p.sent, map[string]any{"files": list})
	return true
}

func (p *purges) Detached(_ string, s *PurgeScope) { p.detached = append(p.detached, s) }

// take returns the purges since the last call with the URLs of each in a fixed order: rows of one product come in no order.
func (p *purges) take() string { out := sorted(p.sent); p.sent = nil; return out }

func sorted(sent []any) string {
	for _, x := range sent {
		if files, ok := x.(map[string]any)["files"].([]any); ok {
			slices.SortFunc(files, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
		}
	}
	b, _ := json.Marshal(sent)
	return strings.ReplaceAll(string(b), "null", "[]")
}

func readFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	target, err := filepath.EvalSymlinks(filepath.Join(dir, "current"))
	if err != nil {
		t.Fatal(err)
	}
	return readGeneration(t, target)
}

func readGeneration(t *testing.T, target string) map[string]string {
	out := map[string]string{}
	err := filepath.WalkDir(target, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "marker.json" {
			return err
		}
		b, err := os.ReadFile(path)
		name, _ := filepath.Rel(target, path)
		out[name] = string(b)
		return err
	})
	if err != nil {
		t.Error(err)
	}
	return out
}

// undated drops the time a file was built, the only part that depends on the run. That the time does not move on a file that
// was taken over is checked separately.
var undated = regexp.MustCompile(`("lastUpdated":")\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z`)

// Each scenario publishes a shop, edits it and publishes again, as the TypeScript engine did (testdata/README.md). Every
// file must have the same bytes, every refused publication the same error, and the same pages must be purged.
// ENGINE_MANIFEST_CORPUS points at a larger generated file.
func TestMatchesTypeScriptGenerations(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "4")
	ops, compared, bad, scenario := map[string]int{}, 0, 0, 0
	replay.Lines(t, "manifest.jsonl.gz", "ENGINE_MANIFEST_CORPUS", func(steps []replay.Step) {
		scenario++
		dir, sent := t.TempDir(), &purges{}
		want, before := map[string]string{}, map[string]string{}
		for i, s := range steps {
			if s.SQL != nil {
				for _, sql := range s.SQL {
					if _, err := owner.Exec(t.Context(), sql); err != nil {
						t.Fatalf("%v\n%s", err, sql)
					}
				}
				continue
			}
			var o struct {
				Op, Store, File, Error string
				Args                   struct {
					VariantIDs []string `json:"variantIds"`
					ProductIDs []string `json:"productIds"`
					Purge      *bool
				}
				Products int
				Files    map[string]*string
				Purged   []any
			}
			if err := json.Unmarshal(s.Raw, &o); err != nil {
				t.Fatal(err)
			}
			ops[o.Op]++
			report := func(format string, args ...any) {
				if bad++; bad <= 8 {
					t.Errorf("scenario %d step %d %s: %s", scenario, i, o.Op, fmt.Sprintf(format, args...))
				}
			}
			if o.Op == "touch" {
				old := time.Unix(1, 0)
				if err := os.Chtimes(filepath.Join(dir, "current", o.File), old, old); err != nil {
					t.Fatal(err)
				}
				continue
			}
			p := &Publisher{DB: db, Stores: stores.NewResolver(db, true, "", nil), Purge: sent, Now: time.Now}
			out, err := p.Publish(t.Context(), Request{Dir: dir, StoreSlug: o.Store, VariantIDs: o.Args.VariantIDs, ProductIDs: o.Args.ProductIDs, NoPurge: o.Args.Purge != nil && !*o.Args.Purge})
			if o.Error != "" {
				ops["error"]++
				if err == nil || err.Error() != o.Error {
					report("error %v, want %s", err, o.Error)
				}
				continue
			}
			if err != nil || out.Products != o.Products {
				report("%d products (%v), want %d", out.Products, err, o.Products)
				continue
			}
			for name, body := range o.Files {
				if body != nil {
					want[name] = *body
				}
			}
			maps.DeleteFunc(want, func(name, _ string) bool { _, ok := o.Files[name]; return !ok })
			got := readFiles(t, dir)
			for name, body := range o.Files {
				if (body == nil) != (before[name] == got[name]) {
					report("%s was taken over from the last generation by one engine only", name)
				}
			}
			before = maps.Clone(got)
			for name := range want {
				compared++
				got[name], want[name] = undated.ReplaceAllString(got[name], "$1"), undated.ReplaceAllString(want[name], "$1")
				if got[name] != want[name] {
					n := 0
					for n < len(got[name]) && n < len(want[name]) && got[name][n] == want[name][n] {
						n++
					}
					n = max(0, n-80)
					report("%s\n got: …%.300s\nwant: …%.300s", name, got[name][min(n, len(got[name])):], want[name][n:])
				}
			}
			if len(got) != len(want) {
				report("%d files, want %d", len(got), len(want))
			}
			if a, b := sent.take(), sorted(o.Purged); a != b {
				report("purged\n got: %s\nwant: %s", a, b)
			}
		}
	})
	for _, k := range []string{"full", "stock", "edit", "rename", "archive", "variant", "unknown", "foreign", "tampered", "both", "new", "error"} {
		if ops[k] == 0 {
			t.Errorf("the corpus holds no %q step", k)
		}
	}
	t.Logf("%d scenarios, steps %v, %d files compared, %d mismatches", scenario, ops, compared, bad)
}

type shop struct {
	run                func(sql string, args ...any) error
	one                func(into any, sql string, args ...any) error
	db                 *tenancy.DB
	id, slug, dir      string
	products, variants []string
}

func newShop(t *testing.T, products int) *shop {
	t.Helper()
	owner := testdb.Owner(t)
	s := &shop{db: testdb.Open(t, "8"), slug: fmt.Sprintf("trigger-%d", time.Now().UnixNano()), dir: t.TempDir()}
	s.id = testdb.Store(t, owner, s.slug, "{}")
	s.run = func(sql string, args ...any) error { _, err := owner.Exec(t.Context(), sql, args...); return err }
	s.one = func(into any, sql string, args ...any) error {
		return owner.QueryRow(t.Context(), sql, args...).Scan(into)
	}
	for i := range products {
		var p, v string
		if err := owner.QueryRow(t.Context(), `WITH p AS (INSERT INTO product (store_id, slug, name, status) VALUES ($1, $2, $2, 'active') RETURNING id),
			v AS (INSERT INTO product_variant (store_id, product_id, sku, name, price) SELECT $1, id, $2, 'V', 100 FROM p RETURNING id, product_id) SELECT product_id::text, id::text FROM v`,
			s.id, fmt.Sprintf("p%02d", i)).Scan(&p, &v); err != nil {
			t.Fatal(err)
		}
		s.exec(t, "INSERT INTO stock (store_id, variant_id, on_hand) VALUES ($1, $2, 1)", s.id, v)
		s.products, s.variants = append(s.products, p), append(s.variants, v)
	}
	return s
}

func (s *shop) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if err := s.run(sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *shop) publisher(p Purger) *Publisher {
	return &Publisher{DB: s.db, Stores: stores.NewResolver(s.db, true, "", nil), Purge: p, Now: time.Now}
}

func (s *shop) pending(t *testing.T) (n int) {
	t.Helper()
	if err := s.one(&n, "SELECT count(*) FROM catalog_manifest_pending WHERE store_id = $1", s.id); err != nil {
		t.Fatal(err)
	}
	return n
}

// inStock is each product's flag in both lists and both details, which must agree.
func (s *shop) inStock(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for name, body := range readFiles(t, s.dir) {
		v := jsval.Parse(json.RawMessage(body))
		list, isList := jsval.Get(v, "products").([]any)
		if !isList {
			list = []any{v}
		}
		for _, p := range list {
			slug, flag := jsval.Get(p, "slug").(string), jsval.Get(p, "inStock").(bool)
			if old, seen := out[slug]; seen && old != flag {
				t.Errorf("%s disagrees about %s", name, slug)
			}
			out[slug] = flag
		}
	}
	return out
}

func exclusive() (Lease, *atomic.Int32) {
	var mu sync.Mutex
	var runs atomic.Int32
	return func(ctx context.Context, _ string, fn func(context.Context) error) (bool, error) {
		if !mu.TryLock() {
			return false, nil
		}
		defer mu.Unlock()
		runs.Add(1)
		return true, fn(ctx)
	}, &runs
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func (s *shop) trigger(t *testing.T, pub *Publisher, lease Lease) *Trigger {
	t.Helper()
	tr, err := NewTrigger(tenancy.JobScope(t.Context()), pub, lease, Config{true, s.dir, s.slug}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// The manifest follows every stock commit at once, each time and in both directions, and a variant without a stock row is
// not available.
func TestStockChangeIsPublishedImmediately(t *testing.T) {
	s := newShop(t, 3)
	lease, runs := exclusive()
	purge := &purges{}
	tr := s.trigger(t, s.publisher(purge), lease)
	for i, sql := range []string{"UPDATE stock SET allocated = on_hand WHERE variant_id = $1", "UPDATE stock SET incoming = 2 WHERE variant_id = $1", "DELETE FROM stock WHERE variant_id = $1"} {
		s.exec(t, sql, s.variants[1])
		tr.StockChanged(s.slug, s.variants[1])
		tr.Wait()
		if got := s.inStock(t); got["p01"] != (i == 1) || !got["p00"] || !got["p02"] || len(got) != 3 {
			t.Fatalf("after %q: %v", sql, got)
		}
	}
	if runs.Load() != 3 || s.pending(t) != 0 || len(purge.sent) != 0 {
		t.Fatalf("%d publications, %d markers, purged %v", runs.Load(), s.pending(t), purge.sent)
	}
	s.exec(t, "UPDATE product SET name = 'Renamed' WHERE id = $1", s.products[0])
	tr.ContentChanged(s.slug, s.products[:1], nil)
	tr.Wait()
	if got := purge.take(); !strings.Contains(got, "/products/p00/") || strings.Contains(got, "hosts") {
		t.Fatalf("a content edit purged %s", got)
	}
}

// Changes during a publication share one more, and that one sees the last of them.
func TestChangesDuringAPublicationShareTheNext(t *testing.T) {
	s := newShop(t, 12)
	lease, runs := exclusive()
	tr := s.trigger(t, s.publisher(nil), lease)
	tr.StockChanged(s.slug)
	for i, v := range s.variants {
		s.exec(t, "UPDATE stock SET on_hand = 0 WHERE variant_id = $1", v)
		if i%2 == 0 {
			tr.StockChanged(s.slug, v)
		} else {
			tr.StockChanged(s.slug)
		}
	}
	tr.Wait()
	for slug, flag := range s.inStock(t) {
		if flag {
			t.Errorf("%s is still in stock", slug)
		}
	}
	if s.pending(t) != 0 {
		t.Error("the marker was not cleared")
	}
	t.Logf("%d publications for 13 changes", runs.Load())
}

// A process that finds another one publishing must not leave its change to the two-minute drain.
func TestABusyLeaseDelaysButDoesNotLoseAChange(t *testing.T) {
	s := newShop(t, 2)
	lease, _ := exclusive()
	tr := s.trigger(t, s.publisher(nil), lease)
	tr.StockChanged(s.slug)
	tr.Wait()
	held, release := make(chan struct{}), make(chan struct{})
	var other sync.WaitGroup
	other.Go(func() {
		_, _ = lease(t.Context(), s.slug, func(context.Context) error { close(held); <-release; return nil })
	})
	<-held
	s.exec(t, "UPDATE stock SET on_hand = 0 WHERE variant_id = $1", s.variants[0])
	tr.StockChanged(s.slug, s.variants[0])
	time.Sleep(150 * time.Millisecond)
	if !s.inStock(t)["p00"] {
		t.Fatal("published without the lease")
	}
	close(release)
	other.Wait()
	tr.Wait()
	if s.inStock(t)["p00"] || s.pending(t) != 0 {
		t.Fatal("the change was lost")
	}
}

// What a failed attempt still owes stays on record, and the drain pays it. A failed purge counts as owed too.
func TestDrainRecoversLostPublications(t *testing.T) {
	s := newShop(t, 2)
	lease, _ := exclusive()
	purge := &purges{}
	broken := func(context.Context, string, func(context.Context) error) (bool, error) {
		return true, errors.New("the process died here")
	}
	s.trigger(t, s.publisher(purge), broken).changedAndWait(s)
	if s.pending(t) != 1 {
		t.Fatal("no durable marker")
	}
	tr := s.trigger(t, s.publisher(purge), lease)
	if err := tr.Drain(t.Context(), time.Hour); err != nil || s.pending(t) != 1 {
		t.Fatal("a fresh marker belongs to its own attempt", err)
	}
	if err := tr.Drain(t.Context(), 0); err != nil || s.pending(t) != 0 || len(s.inStock(t)) != 2 {
		t.Fatal("the drain did not publish", err)
	}
	purge.fail.Store(true)
	tr.ContentChanged(s.slug, s.products[:1], nil)
	tr.Wait()
	if s.pending(t) != 1 {
		t.Fatal("a failed purge was forgotten")
	}
	purge.fail.Store(false)
	if err := tr.Drain(t.Context(), 0); err != nil || s.pending(t) != 0 {
		t.Fatal("the failed purge was not repeated", err)
	}
}

func (t *Trigger) changedAndWait(s *shop) { t.StockChanged(s.slug); t.Wait() }

func TestAnotherStoreOnlyPurges(t *testing.T) {
	s := newShop(t, 1)
	lease, runs := exclusive()
	purge := &purges{}
	tr := s.trigger(t, s.publisher(purge), lease)
	pages := &PurgeScope{ProductPaths: []string{"/products/x/"}}
	tr.StockChanged("another")
	tr.ContentChanged("another", []string{"x"}, pages)
	tr.Wait()
	if runs.Load() != 0 || len(purge.detached) != 1 || purge.detached[0] != pages {
		t.Fatalf("%d publications, detached %v", runs.Load(), purge.detached)
	}
}

// Writers without a lease, which should never happen, must still never show a reader a mixed or partial catalogue.
func TestReadersSeeWholeGenerationsUnderConcurrentWriters(t *testing.T) {
	s := newShop(t, 10)
	pub := s.publisher(nil)
	if _, err := pub.Publish(t.Context(), Request{Dir: s.dir, StoreSlug: s.slug}); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	var reads, scoped atomic.Int32
	for range 3 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				target, err := filepath.EvalSymlinks(filepath.Join(s.dir, "current"))
				if err != nil {
					t.Error(err)
					return
				}
				files := readGeneration(t, target)
				if len(files) != 22 {
					t.Errorf("%d files in a published generation", len(files))
				}
				var list envelope
				if err := json.Unmarshal([]byte(files["shop-catalog.v2.json"]), &list); err != nil || list.TotalItems != 10 {
					t.Errorf("manifest: %v, %d items", err, list.TotalItems)
				}
				for _, raw := range list.Products { // the list and the detail of one generation tell the same stock
					p := jsval.Parse(raw)
					d := jsval.Parse(json.RawMessage(files["products-v2/"+jsval.Get(p, "slug").(string)+".json"]))
					if jsval.Get(p, "inStock") != jsval.Get(d, "inStock") {
						t.Errorf("list and detail of %v differ", jsval.Get(p, "slug"))
					}
				}
				reads.Add(1)
			}
		})
	}
	for w := range 4 {
		db := s.db
		writers.Go(func() {
			for i := range 12 {
				r := Request{Dir: s.dir, StoreSlug: s.slug}
				v := s.variants[(w*3+i)%len(s.variants)]
				if i%3 != 0 {
					r.VariantIDs = []string{v}
					scoped.Add(1)
				}
				if err := db.WithStore(t.Context(), s.id, func(ctx context.Context, tx *tenancy.Tx) error {
					_, err := tx.Exec(ctx, "UPDATE stock SET on_hand = 1 - on_hand WHERE variant_id = $1", v)
					return err
				}); err != nil {
					t.Error(err)
				}
				if _, err := pub.Publish(t.Context(), r); err != nil {
					t.Error(err)
				}
			}
		})
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	left, _ := filepath.Glob(filepath.Join(s.dir, ".current-*"))
	if len(left) != 0 || readReusable(s.dir, s.slug) == nil {
		t.Fatalf("left over: %v, or the last generation cannot be built on", left)
	}
	t.Logf("48 publications (%d scoped), %d complete reads", scoped.Load(), reads.Load())
}

func TestForeignDirectoriesAreRefused(t *testing.T) {
	s, other := newShop(t, 1), newShop(t, 1)
	pub := s.publisher(nil)
	if _, err := pub.Publish(t.Context(), Request{Dir: s.dir, StoreSlug: s.slug}); err != nil {
		t.Fatal(err)
	}
	before := readFiles(t, s.dir)
	if _, err := pub.Publish(t.Context(), Request{Dir: s.dir, StoreSlug: other.slug}); err == nil || err.Error() != "Refusing foreign catalog destination" {
		t.Fatal(err)
	}
	if !maps.Equal(before, readFiles(t, s.dir)) {
		t.Fatal("the refused publication changed the files")
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "generations"))
	if len(entries) != 1 {
		t.Fatalf("%d generations left", len(entries))
	}
}

// Generations older than the readers' grace go; the previous one and anything unidentified stay.
func TestOldGenerationsAreRemoved(t *testing.T) {
	s := newShop(t, 2)
	pub := s.publisher(nil)
	at := time.Now()
	pub.Now = func() time.Time { return at }
	for range 3 {
		at = at.Add(11 * time.Minute)
		if _, err := pub.Publish(t.Context(), Request{Dir: s.dir, StoreSlug: s.slug, VariantIDs: s.variants[:1]}); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(s.dir, "generations", "not-ours"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "generations"))
	if len(entries) != 3 || len(s.inStock(t)) != 2 {
		t.Fatalf("%d directories left, want the current one, the previous one and the foreign one", len(entries))
	}
}

// Of equal names the product that did not change keeps its place, so that a stock change never reorders the shop.
func TestMergeKeepsUnchangedFirst(t *testing.T) {
	list := func(rows ...string) (out []listed) {
		for _, r := range rows {
			slug, name, _ := strings.Cut(r, "=")
			out = append(out, listed{slug: slug, name: name})
		}
		return out
	}
	got := ""
	for _, e := range merge(list("a=Axe", "b=écru", "c=Zip"), list("z=Zip", "y=ECRU", "x=Écru", "w=axe")) {
		got += e.slug
	}
	if got != "waybxcz" { // as Node orders them
		t.Fatal(got)
	}
}
