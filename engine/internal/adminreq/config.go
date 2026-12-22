package adminreq

import (
	"context"
	"log/slog"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Configs changes store.config.
type Configs struct {
	DB    *tenancy.DB
	Cache *cache.Service
	// Changed drops the store from this process's cache. Other processes are told through the database.
	Changed func(slug string)
	Log     *slog.Logger
}

// Step runs in the transaction of an edit.
type Step = func(ctx context.Context, tx *tenancy.Tx) error

// Edit is one change of store.config. Everything in it runs in one transaction, in this order.
type Edit struct {
	Before Step                 // ahead of the config read, for example a second look at the caller's role under a lock
	Change func(config Obj) Obj // must not modify its argument
	Record func(ctx context.Context, tx *tenancy.Tx, before, after Obj) error
	After  Step
}

// offShell reports a key that no page and no content security policy shows. Every other key purges the shop when it changes: a
// new key nobody thought of must not leave old pages at the edge.
func offShell(key string) bool {
	switch key {
	case "previewTokenHash", "notifications", "email", "security", "checklist", "orderNumbering":
		return true
	}
	return false
}

func shellChanged(before, after Obj) (bool, error) {
	seen := map[string]bool{}
	for _, f := range append(Object(before), after...) {
		if seen[f.Key] || offShell(f.Key) {
			continue
		}
		seen[f.Key] = true
		old, err := presence(before, f.Key)
		if err != nil {
			return false, err
		}
		next, err := presence(after, f.Key)
		if err != nil || old != next {
			return true, err
		}
	}
	return false, nil
}

// presence tells an absent key from null.
func presence(o Obj, key string) (string, error) {
	if index(o, key) < 0 {
		return "", nil
	}
	return Encoded(Value(o, key))
}

// Edit applies e to the store and returns the new config. The store row is locked from the read to the commit, so that two
// admins who edit different settings cannot undo each other. A change to the same bytes writes nothing, but is recorded.
func (s Configs) Edit(ctx context.Context, storeID string, e Edit) (after Obj, err error) {
	var slug string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		var shown bool
		if slug, after, shown, err = EditIn(ctx, tx, e); err == nil && shown {
			s.Cache.QueueStoreConfig(ctx, tx, slug)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	s.Announce(ctx, slug)
	return after, nil
}

// EditIn is Edit inside the caller's transaction. When shown is true the caller queues the purge of the shop, once for all its
// edits; it announces the change after the commit.
func EditIn(ctx context.Context, tx *tenancy.Tx, e Edit) (slug string, after Obj, shown bool, err error) {
	if e.Before != nil {
		if err := e.Before(ctx, tx); err != nil {
			return "", nil, false, err
		}
	}
	var raw string
	if err := tx.QueryRow(ctx, "select slug, coalesce(config, '{}')::text from store where id = $1 for no key update", tx.StoreID()).Scan(&slug, &raw); err != nil {
		return "", nil, false, err
	}
	stored, err := reqin.Decode([]byte(raw))
	if err != nil {
		return "", nil, false, err
	}
	before := Object(stored)
	after = e.Change(before)
	old, err := Encoded(before)
	if err != nil {
		return "", nil, false, err
	}
	next, err := Encoded(after)
	if err != nil {
		return "", nil, false, err
	}
	if old != next {
		if _, err := tx.Exec(ctx, "update store set config = $2::text::jsonb where id = $1", tx.StoreID(), next); err != nil {
			return "", nil, false, err
		}
	}
	if e.Record != nil {
		if err := e.Record(ctx, tx, before, after); err != nil {
			return "", nil, false, err
		}
	}
	if e.After != nil {
		if err := e.After(ctx, tx); err != nil {
			return "", nil, false, err
		}
	}
	shown, err = shellChanged(before, after)
	return slug, after, shown, err
}

// Announce tells every process to read the store again. Without it they notice within a minute.
func (s Configs) Announce(ctx context.Context, slug string) {
	s.Changed(slug)
	payload, err := Encoded(Obj{KV("slug", slug)})
	if err == nil {
		err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "select pg_notify('store_cache_invalidate', $1)", payload)
			return err
		})
	}
	if err != nil {
		s.Log.Error("store cache invalidation broadcast failed (60s TTL is the fallback)", "err", err)
	}
}
