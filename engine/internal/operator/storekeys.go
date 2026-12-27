package operator

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// storeKeys seals the keys that are still in the stores' settings and takes them out of there. Without --apply it only says what it
// would do. It names services and stores, never a value. A key that is sealed already is the one in use, and stays.
func storeKeys(r *run) int {
	const prefix = "[store-keys] failed"
	apply := slices.Contains(r.args, "--apply")
	c, db, err := r.database()
	if err != nil {
		return r.failed(prefix, err)
	}
	key, err := secrets.ParseKey(c.MasterKey)
	if err != nil {
		return r.failed(prefix, err)
	}
	type store struct{ id, slug string }
	var stores []store
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT id::text, slug FROM store ORDER BY slug")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s store
			if err := rows.Scan(&s.id, &s.slug); err != nil {
				return err
			}
			stores = append(stores, s)
		}
		return rows.Err()
	}); err != nil {
		return r.failed(prefix, err)
	}
	total := 0
	for _, s := range stores {
		var found []string
		if err := db.WithStore(r.ctx, s.id, func(ctx context.Context, tx *tenancy.Tx) error {
			var config json.RawMessage
			if err := tx.QueryRow(ctx, "SELECT coalesce(config, '{}') FROM store WHERE id = $1 FOR UPDATE", tx.StoreID()).Scan(&config); err != nil {
				return err
			}
			root := jsval.Parse(config)
			text := func(path ...string) string { t, _ := jsval.Text(jsval.Get(root, path...)); return t }
			signIn, forms := turnstile.Config{}.AccountSecret(config), turnstile.Config{}.FormSecret(config)
			if signIn == "" || forms == "" { // a setting that one of them cannot use: taking it out would change what it does
				signIn, forms = "", ""
			}
			for _, k := range []struct {
				name  storekeys.Name
				value string
				paths []string
			}{
				{storekeys.Listmonk, text("listmonk", "apiToken"), []string{"{listmonk,apiToken}"}},
				{storekeys.SheerIDWebhook, text("sheerid", "webhookSecret"), []string{"{sheerid,webhookSecret}"}},
				{storekeys.SheerIDClient, text("sheerid", "clientSecret"), []string{"{sheerid,clientSecret}"}},
				{storekeys.TurnstileSignIn, signIn, nil}, // the next one takes them out
				{storekeys.TurnstileForms, forms, []string{"{turnstileSecret}", "{turnstileSecretKey}", "{turnstile_secret_key}", "{turnstile,secretKey}"}},
			} {
				if k.value == "" {
					continue
				}
				found = append(found, string(k.name.Provider)+"."+k.name.Field)
				if !apply {
					continue
				}
				saved, err := storekeys.Open(ctx, tx, key, k.name, "")
				if err != nil {
					return err
				}
				if saved == "" {
					if err := storekeys.Save(ctx, tx, key, k.name, k.value, "system:store-keys"); err != nil {
						return err
					}
				}
				// What is sealed must open again before the only other copy goes.
				if again, err := storekeys.Open(ctx, tx, key, k.name, ""); err != nil {
					return err
				} else if saved == "" && again != k.value {
					return secrets.ErrOpen
				}
				for _, p := range k.paths {
					if _, err := tx.Exec(ctx, "UPDATE store SET config = config #- $2::text::text[] WHERE id = $1", tx.StoreID(), p); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return r.failed(prefix, err)
		}
		if total += len(found); len(found) > 0 {
			r.out("[store-keys] %s: %s", s.slug, strings.Join(found, ", "))
		}
	}
	if apply {
		r.out("[store-keys] sealed %d key(s)", total)
	} else {
		r.out("[store-keys] dry run: %d key(s) to seal; run again with --apply", total)
	}
	return 0
}
