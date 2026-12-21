package stores

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeRegistry struct {
	rows  []Store
	scans atomic.Int32
	hold  chan struct{}
	err   error
}

func (f *fakeRegistry) Stores(context.Context) ([]Store, error) {
	f.scans.Add(1)
	if f.hold != nil {
		<-f.hold
	}
	return f.rows, f.err
}
func (f *fakeRegistry) StoreBySlug(_ context.Context, slug string) (*Store, error) {
	for i := range f.rows {
		if f.rows[i].Slug == slug {
			return &f.rows[i], nil
		}
	}
	return nil, f.err
}
func store(id, slug, hosts string) Store {
	return Store{ID: id, Slug: slug, Config: json.RawMessage(`{"hostnames":` + hosts + `}`)}
}

func TestHostMatchingIsDeterministic(t *testing.T) {
	rows := []Store{
		store("3", "parent", `["example.com"]`), store("2", "child", `["shop.example.com"]`),
		store("9", "tie-b", `["tie.example.org"]`), store("1", "tie-a", `["tie.example.org"]`), store("4", "bare", `["com"," ",5]`),
	}
	cases := map[string]string{"example.com": "parent", "shop.example.com": "child", "a.shop.example.com": "child", "x.example.com": "parent",
		"notexample.com": "", "tie.example.org": "tie-a", "other.com": "", "com": "bare"}
	for host, want := range cases {
		for range 2 {
			got := ""
			if s := PickForHost(rows, host, host); s != nil {
				got = s.Slug
			}
			if got != want {
				t.Errorf("%s -> %q, want %q", host, got, want)
			}
			rows[0], rows[4] = rows[4], rows[0] // row order must not matter
		}
	}
}

func TestProductionNeverFallsBack(t *testing.T) {
	reg := &fakeRegistry{rows: []Store{store("1", "damned", `["a.example"]`)}}
	var re *RoutingError
	if _, err := NewResolver(reg, true, "damned", nil).ForRequest(t.Context(), "", "", "unknown.example"); !errors.As(err, &re) {
		t.Fatalf("got %v, want a routing refusal", err)
	}
	if s, err := NewResolver(reg, false, "damned", nil).ForRequest(t.Context(), "", "", "unknown.example"); err != nil || s.Slug != "damned" {
		t.Fatalf("development default: %v %v", s, err)
	}
	if s, err := NewResolver(reg, true, "damned", []string{"buy"}).ForRequest(t.Context(), "", "BUY.a.example:443, proxy", "x"); err != nil || s.Slug != "damned" {
		t.Fatalf("prefix strip and forwarded host: %v %v", s, err)
	}
}

func TestConcurrentLookupsShareOneScan(t *testing.T) {
	reg := &fakeRegistry{rows: []Store{store("1", "s", `["a.example"]`)}, hold: make(chan struct{})}
	r := NewResolver(reg, true, "", nil)
	var wg sync.WaitGroup
	var started atomic.Int32
	for range 20 {
		wg.Go(func() {
			started.Add(1)
			if s, err := r.ByHost(context.Background(), "a.example"); err != nil || s == nil {
				t.Errorf("%v %v", s, err)
			}
		})
	}
	for started.Load() < 20 || reg.scans.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // the registry is held, so a second scan could only start now
	if n := reg.scans.Load(); n != 1 {
		t.Fatalf("%d scans in flight for one host", n)
	}
	close(reg.hold)
	wg.Wait()
	before := reg.scans.Load()
	for range 5 {
		_, _ = r.ByHost(t.Context(), "missing.example")
	}
	if n := reg.scans.Load(); n != before+1 {
		t.Fatalf("an unknown host was scanned %d times, want 1", n-before)
	}
}

// A scan that began before an invalidation may answer its own caller but must not be cached.
func TestInvalidationBeatsAnOlderScan(t *testing.T) {
	reg := &fakeRegistry{rows: []Store{store("1", "s", `["a.example"]`)}, hold: make(chan struct{})}
	r := NewResolver(reg, true, "", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.ByHost(context.Background(), "a.example")
	}()
	for reg.scans.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	r.Invalidate("s", "")
	close(reg.hold)
	<-done
	if _, err := r.ByHost(t.Context(), "a.example"); err != nil || reg.scans.Load() != 2 {
		t.Fatalf("a scan older than the invalidation was cached (%d scans, err %v)", reg.scans.Load(), err)
	}
}
