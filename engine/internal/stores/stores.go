// Package stores resolves a request to exactly one store. Precedence: the x-store-slug header, then the forwarded or
// direct Host matched against store.config.hostnames, then (never in production) the development default. An unmatched
// production host is a 404, never a silent fallback to some store.
package stores

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Store = tenancy.StoreRow

type Registry interface {
	StoreBySlug(ctx context.Context, slug string) (*Store, error)
	Stores(ctx context.Context) ([]Store, error)
}

// RoutingError is always a 404 and safe to show.
type RoutingError struct{ Message string }

func (e *RoutingError) Error() string { return e.Message }

const (
	cacheTTL        = 60 * time.Second
	maxEntries      = 1000
	negativeTTL     = 15 * time.Second
	negativeEntries = 1000
	maxHostLength   = 253
	exactMatch      = 1_000_000
)

type entry struct {
	store   *Store // nil: remembered miss
	expires time.Time
}

type flight struct {
	done  chan struct{}
	store *Store
	err   error
}

// Resolver caches the registry per process. All of its state is behind mu.
type Resolver struct {
	reg           Registry
	production    bool
	devSlug       string
	stripPrefixes []string
	now           func() time.Time

	mu         sync.Mutex
	slugs      map[string]entry
	hosts      map[string]entry
	misses     map[string]entry
	inflight   map[string]*flight
	generation uint64
}

func NewResolver(reg Registry, production bool, devSlug string, stripPrefixes []string) *Resolver {
	return &Resolver{reg: reg, production: production, devSlug: devSlug, stripPrefixes: stripPrefixes, now: time.Now,
		slugs: map[string]entry{}, hosts: map[string]entry{}, misses: map[string]entry{}, inflight: map[string]*flight{}}
}

// Invalidate drops cached stores. An empty slug and host drops everything. Host entries of the slug go too, and a scan
// already in flight cannot write its older answer back.
func (r *Resolver) Invalidate(slug, host string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	clear(r.misses) // a hostname change can turn any earlier miss into a match
	if slug == "" && host == "" {
		clear(r.slugs)
		clear(r.hosts)
		return
	}
	if slug != "" {
		delete(r.slugs, slug)
		for h, e := range r.hosts {
			if e.store.Slug == slug {
				delete(r.hosts, h)
			}
		}
	}
	if host != "" {
		delete(r.hosts, host)
	}
}

func (r *Resolver) read(m map[string]entry, key string) (*Store, bool) {
	e, ok := m[key]
	if !ok {
		return nil, false
	}
	if !r.now().Before(e.expires) {
		delete(m, key)
		return nil, false
	}
	return e.store, true
}

func (r *Resolver) write(m map[string]entry, key string, s *Store, ttl time.Duration, limit int) {
	if len(m) >= limit {
		var oldest string
		var at time.Time
		for k, e := range m {
			if oldest == "" || e.expires.Before(at) {
				oldest, at = k, e.expires
			}
		}
		delete(m, oldest)
	}
	m[key] = entry{store: s, expires: r.now().Add(ttl)}
}

var slugShape = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9_-]{0,62}[a-z0-9])?$`)

func (r *Resolver) BySlug(ctx context.Context, slug string) (*Store, error) {
	if !slugShape.MatchString(slug) {
		return nil, &RoutingError{"invalid slug format"}
	}
	r.mu.Lock()
	s, ok := r.read(r.slugs, slug)
	gen := r.generation
	r.mu.Unlock()
	if ok {
		return s, nil
	}
	s, err := r.reg.StoreBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, &RoutingError{"unknown store: " + slug}
	}
	r.mu.Lock()
	if gen == r.generation {
		r.write(r.slugs, slug, s, cacheTTL, maxEntries)
	}
	r.mu.Unlock()
	return s, nil
}

// ByHost returns nil when no store declares host. Concurrent lookups of one host share a single registry read, so a
// flood of requests for an unknown host costs one query per negativeTTL.
func (r *Resolver) ByHost(ctx context.Context, host string) (*Store, error) {
	if host == "" || len(host) > maxHostLength {
		return nil, nil
	}
	r.mu.Lock()
	if s, ok := r.read(r.hosts, host); ok {
		r.mu.Unlock()
		return s, nil
	}
	if _, ok := r.read(r.misses, host); ok {
		r.mu.Unlock()
		return nil, nil
	}
	if f, ok := r.inflight[host]; ok {
		r.mu.Unlock()
		select {
		case <-f.done:
			return f.store, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{})}
	r.inflight[host] = f
	gen := r.generation
	r.mu.Unlock()

	// Detached from the first caller: its disconnect must not fail every request sharing this lookup.
	scan, cancel := context.WithTimeout(context.WithoutCancel(ctx), tenancy.DefaultStoreTxTimeout)
	defer cancel()
	var all []Store
	if all, f.err = r.reg.Stores(scan); f.err == nil {
		f.store = PickForHost(all, host, StripHostPrefix(host, r.stripPrefixes))
	}
	r.mu.Lock()
	delete(r.inflight, host)
	if f.err == nil && gen == r.generation {
		if f.store != nil {
			r.write(r.hosts, host, f.store, cacheTTL, maxEntries)
		} else {
			r.write(r.misses, host, nil, negativeTTL, negativeEntries)
		}
	}
	r.mu.Unlock()
	close(f.done)
	return f.store, f.err
}

// ForRequest applies the precedence in the package comment.
func (r *Resolver) ForRequest(ctx context.Context, slugHeader, forwardedHost, host string) (*Store, error) {
	if slugHeader != "" {
		return r.BySlug(ctx, slugHeader)
	}
	h := NormalizeHost(forwardedHost)
	if h == "" {
		h = NormalizeHost(host)
	}
	if h != "" {
		s, err := r.ByHost(ctx, h)
		if err != nil || s != nil {
			return s, err
		}
	}
	if !r.production {
		return r.BySlug(ctx, r.devSlug)
	}
	if h == "" {
		return nil, &RoutingError{"missing Host header"}
	}
	return nil, &RoutingError{"no store configured for host: " + h}
}

// NormalizeHost takes the first of a comma-separated list, drops the port, trims and lowercases.
func NormalizeHost(raw string) string {
	first, _, _ := strings.Cut(raw, ",")
	first, _, _ = strings.Cut(strings.TrimSpace(first), ":")
	return strings.ToLower(strings.TrimSpace(first))
}

// StripHostPrefix removes at most one leading label, and only when it is listed.
func StripHostPrefix(host string, prefixes []string) string {
	first, rest, ok := strings.Cut(host, ".")
	if !ok || first == "" {
		return host
	}
	for _, p := range prefixes {
		if p == strings.ToLower(first) {
			return rest
		}
	}
	return host
}

// HostMatchScore is 0 for no match, exactMatch for an exact entry, otherwise the length of the longest parent-domain
// entry. A bare label such as "com" never claims subdomains.
func HostMatchScore(host string, hostnames []string) int {
	host = strings.ToLower(host)
	best := 0
	for _, h := range hostnames {
		e := strings.ToLower(strings.TrimSpace(h))
		if e == "" {
			continue
		}
		if e == host {
			return exactMatch
		}
		suffixOK := strings.Contains(e, ".") && !strings.HasPrefix(e, ".") && !strings.HasSuffix(e, ".")
		if suffixOK && strings.HasSuffix(host, "."+e) && len(e) > best {
			best = len(e)
		}
	}
	return best
}

func hostnames(config json.RawMessage) []string {
	var c struct {
		Hostnames []any `json:"hostnames"`
	}
	if len(config) == 0 || json.Unmarshal(config, &c) != nil {
		return nil
	}
	var out []string
	for _, v := range c.Hostnames {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// PickForHost is deterministic: best score across all stores, the literal host ahead of the prefix-stripped one, ties
// by slug then id. It never depends on row order.
func PickForHost(rows []Store, host, stripped string) *Store {
	var best *Store
	score := 0
	consider := func(s *Store, n int) {
		if n <= 0 {
			return
		}
		if best == nil || n > score || (n == score && (s.Slug < best.Slug || (s.Slug == best.Slug && s.ID < best.ID))) {
			best, score = s, n
		}
	}
	for i := range rows {
		names := hostnames(rows[i].Config)
		consider(&rows[i], HostMatchScore(host, names)*2)
		if stripped != host {
			consider(&rows[i], HostMatchScore(stripped, names))
		}
	}
	return best
}
