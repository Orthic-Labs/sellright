package manifest

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Lease runs fn while this process is the only publisher of the store. ran is false when another one holds the lease.
type Lease func(ctx context.Context, storeSlug string, fn func(context.Context) error) (ran bool, err error)

// Trigger turns committed changes into publications, at once: there is no timer, debounce or polling for stock. Changes that
// arrive while a publication runs share the single one that follows it, which starts the moment the first ends. Call its
// methods only after the change has committed; they return at once and never fail the caller.
type Trigger struct {
	pub   *Publisher
	lease Lease
	cfg   Config
	log   *slog.Logger
	base  context.Context
	wait  time.Duration // between attempts while another process holds the lease

	mu       sync.Mutex
	running  bool
	next     *scope // what the following publication has to cover; nil for nothing
	inFlight sync.WaitGroup
}

// Config names the one store this deployment publishes. Without it a content change only purges cached pages.
type Config struct {
	Enabled   bool   // CATALOG_MANIFEST_JOBS_ENABLED
	Dir       string // CATALOG_DIR
	StoreSlug string // STORE_SLUG
}

func (c Config) active() bool { return c.Enabled && c.Dir != "" && c.StoreSlug != "" }

// scope is the set of products to refresh. full wins over any list.
type scope struct {
	full               bool
	variants, products []string
	purge              bool // some change was to content that cached pages show
}

func (s *scope) add(o scope) {
	s.full = s.full || o.full
	s.purge = s.purge || o.purge
	s.variants, s.products = append(s.variants, o.variants...), append(s.products, o.products...)
}

// NewTrigger returns a trigger whose publications live until ctx ends, whatever request or job started them. ctx should be a
// tenancy.JobScope: publishing is background work and must not take a connection from a shopper.
func NewTrigger(ctx context.Context, pub *Publisher, lease Lease, cfg Config, log *slog.Logger) (*Trigger, error) {
	if pub == nil || pub.DB == nil || pub.Stores == nil || pub.Now == nil || lease == nil || log == nil {
		return nil, errors.New("manifest: a dependency is missing")
	}
	return &Trigger{pub: pub, lease: lease, cfg: cfg, log: log, base: ctx, wait: 100 * time.Millisecond}, nil
}

// StockChanged publishes after stock moved. variantIDs must name every variant of the commit, or none: with none the whole
// catalogue is read again, while an incomplete list would leave a product wrong. Cached pages hold no stock, so none is purged.
func (t *Trigger) StockChanged(storeSlug string, variantIDs ...string) {
	t.changed(storeSlug, scope{full: len(variantIDs) == 0, variants: variantIDs}, nil)
}

// ContentChanged publishes after an edit of products, and purges their pages once the new files are live. pages is used only
// where this deployment publishes no manifest for the store: the purge then happens now. nil pages purges the whole host.
func (t *Trigger) ContentChanged(storeSlug string, productIDs []string, pages *PurgeScope) {
	t.changed(storeSlug, scope{full: len(productIDs) == 0, products: productIDs, purge: true}, pages)
}

func (t *Trigger) changed(storeSlug string, s scope, pages *PurgeScope) {
	if !t.cfg.active() || storeSlug != t.cfg.StoreSlug {
		if s.purge && t.pub.Purge != nil {
			t.pub.Purge.Detached(storeSlug, pages)
		}
		return
	}
	s.variants, s.products = slices.Clone(s.variants), slices.Clone(s.products)
	t.inFlight.Go(func() { t.enqueue(s) })
}

// Wait blocks until every publication started so far, and those they lead to, has ended.
func (t *Trigger) Wait() { t.inFlight.Wait() }

func (t *Trigger) enqueue(s scope) {
	st, err := t.pub.Stores.BySlug(t.base, t.cfg.StoreSlug)
	if err != nil {
		t.log.Error("stock-triggered catalog manifest bookkeeping failed", "err", err, "storeSlug", t.cfg.StoreSlug)
		return
	}
	// Every change is durable before it joins a running batch: a publication acknowledges only the marker it covered.
	p, err := mark(t.base, t.pub.DB, st.ID, st.Slug)
	if err != nil {
		t.log.Error("failed to mark catalog manifest regeneration pending (durable retry degraded for this trigger)", "err", err, "storeSlug", st.Slug)
	}
	s.full = s.full || p.full

	t.mu.Lock()
	if t.running {
		if t.next == nil {
			t.next = &scope{}
		}
		t.next.add(s)
		t.mu.Unlock()
		return
	}
	t.running = true
	t.mu.Unlock()

	t.run(st.ID, p.token, s)

	t.mu.Lock()
	next := t.next
	t.running, t.next = false, nil
	t.mu.Unlock()
	if next != nil {
		t.inFlight.Go(func() { t.enqueue(*next) })
	}
}

const giveUpAfter = 75 * time.Second // longer than a crashed holder keeps its lease; after that Drain takes over

func (t *Trigger) run(storeID, token string, s scope) {
	r := Request{Dir: t.cfg.Dir, StoreSlug: t.cfg.StoreSlug, NoPurge: !s.purge}
	if !s.full {
		r.VariantIDs, r.ProductIDs = s.variants, s.products
	}
	deadline := time.Now().Add(giveUpAfter)
	for {
		var out Published
		ran, err := t.lease(t.base, t.cfg.StoreSlug, func(ctx context.Context) (err error) {
			out, err = t.pub.Publish(ctx, r)
			return err
		})
		var purge *PurgeError
		switch {
		case errors.As(err, &purge):
			t.log.Error("catalog published; edge purge failed — durable retry kept", "storeSlug", r.StoreSlug, "generation", purge.Generation)
			return
		case err != nil:
			if t.base.Err() == nil { // otherwise the process is stopping and the next one's Drain publishes
				t.log.Error("stock-triggered catalog manifest regeneration failed", "err", err, "storeSlug", r.StoreSlug)
			}
			return
		case ran:
			t.log.Info("catalog manifest regenerated on stock change", "storeSlug", r.StoreSlug, "products", out.Products, "full", s.full)
			t.acknowledge(storeID, token)
			return
		}
		// Another process is publishing, possibly from rows read before this change. Its publication does not cover the change,
		// so this one still has to happen, as soon as the lease is free.
		if time.Now().After(deadline) {
			t.log.Error("catalog publisher lease stayed busy; the drain will publish", "storeSlug", r.StoreSlug)
			return
		}
		select {
		case <-t.base.Done():
			return
		case <-time.After(t.wait):
		}
	}
}

func (t *Trigger) acknowledge(storeID, token string) {
	if token == "" {
		return
	}
	if err := clearMark(t.base, t.pub.DB, storeID, token); err != nil {
		t.log.Error("failed to clear catalog manifest regeneration pending marker (the drain will retry it harmlessly)", "err", err, "storeId", storeID)
	}
}

// DrainAge is how old a marker must be before Drain takes it: a healthy publication clears its own well within it.
const DrainAge = 90 * time.Second

// Drain publishes what a crashed or failed attempt still owes. The scheduler calls it every two minutes. It is a recovery
// net, not the way stock normally reaches the manifest.
func (t *Trigger) Drain(ctx context.Context, age time.Duration) error {
	if !t.cfg.active() {
		return nil
	}
	owed, err := stale(ctx, t.pub.DB, age)
	if err != nil {
		return err
	}
	for _, p := range owed {
		if p.storeSlug != t.cfg.StoreSlug {
			continue
		}
		ran, err := t.lease(ctx, p.storeSlug, func(ctx context.Context) error {
			_, err := t.pub.Publish(ctx, Request{Dir: t.cfg.Dir, StoreSlug: p.storeSlug})
			return err
		})
		if err != nil {
			t.log.Error("catalog-manifest-drain retry failed — marker left in place for the next pass", "err", err, "storeSlug", p.storeSlug)
			continue
		}
		if ran {
			t.acknowledge(p.storeID, p.token)
			t.log.Info("recovered a lost catalog regeneration", "storeSlug", p.storeSlug, "pendingSince", p.requestedAt)
		}
	}
	return nil
}
