package operator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/migrator"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// dataCheck reads a database and changes nothing. `sealed`: every stored credential and authenticator secret opens with
// SELLRIGHT_MASTER_KEY; a restore asks it of the loaded copy. `journal`: the applied migrations are, row by row, the ones of
// this build; it is asked before a database made elsewhere is taken over. Without an argument it does both. The database
// owner runs it. It names what does not open, and never prints a value.
func dataCheck(r *run) int {
	const prefix = "[data-check] failed"
	which, given := r.arg(0)
	if given && which != "sealed" && which != "journal" || len(r.args) > 1 {
		r.errf("usage: sellright-engine data-check [sealed|journal]")
		return 1
	}
	c, db, err := r.database()
	if err != nil {
		return r.failed(prefix, err)
	}
	var results []check
	if which != "journal" {
		x, err := r.sealed(db, c.MasterKey)
		if err != nil {
			return r.failed(prefix, err)
		}
		results = append(results, x)
	}
	if which != "sealed" {
		x, err := r.journal(db)
		if err != nil {
			return r.failed(prefix, err)
		}
		results = append(results, x)
	}
	return r.report("[data-check]", results)
}

func (r *run) sealed(db *tenancy.DB, master string) (check, error) {
	var stores []string
	type factor struct{ id, stored string }
	var factors []factor
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := each(ctx, tx, "SELECT id::text, '' FROM store ORDER BY created_at, id", func(id, _ string) { stores = append(stores, id) }); err != nil {
			return err
		}
		return each(ctx, tx, "SELECT id::text, totp_secret FROM admin_user WHERE totp_secret LIKE 'enc1:%' ORDER BY id", func(id, stored string) { factors = append(factors, factor{id, stored}) })
	}); err != nil {
		return check{}, err
	}
	opened := 0
	var shut []string
	key, keyErr := secrets.ParseKey(master)
	for _, store := range stores {
		if err := db.WithStore(r.ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
			var scopes []secrets.Scope
			if err := each(ctx, tx, "SELECT provider, mode || ':' || field FROM store_secret WHERE store_id = $1 ORDER BY 1, 2", func(provider, rest string) {
				mode, field, _ := strings.Cut(rest, ":")
				scopes = append(scopes, secrets.Scope{Provider: secrets.Provider(provider), Mode: mode, Field: field})
			}, store); err != nil {
				return err
			}
			for _, s := range scopes {
				err := keyErr
				if err == nil {
					_, err = secrets.Resolve(ctx, tx, key, s, "")
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					shut = append(shut, fmt.Sprintf("%s %s %s", s.Provider, s.Mode, s.Field))
					continue
				}
				opened++
			}
			return nil
		}); err != nil {
			return check{}, err
		}
	}
	for _, f := range factors {
		if _, err := auth.OpenTOTPSecret(master, f.id, f.stored); err != nil {
			shut = append(shut, "the authenticator of admin "+f.id)
			continue
		}
		opened++
	}
	switch {
	case len(shut) > 0:
		return check{"sealed", failed, fmt.Sprintf("%d of %d stored secrets do not open with this master key: %s", len(shut), len(shut)+opened, short(shut))}, nil
	case opened == 0:
		return check{"sealed", skipped, "no stored secrets, so nothing shows whether the master key belongs to this database"}, nil
	}
	return check{"sealed", passed, fmt.Sprintf("%d stored secret(s) open with this master key", opened)}, nil
}

// journal compares the database's journal with the migrations of this build. Rows newer than all of ours belong to a later
// release, whose schema this one accepts.
func (r *run) journal(db *tenancy.DB) (check, error) {
	dir, set := r.Env("MIGRATIONS_DIR")
	if !set {
		dir, _ = r.Env("SELLRIGHT_MIGRATIONS_DIR")
	}
	ours, err := migrator.ReadFiles(dir)
	if err != nil {
		return check{}, err
	}
	if len(ours) == 0 {
		return check{}, errors.New("this build has no migrations")
	}
	rows := map[string]string{}
	var twice []string
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		return each(ctx, tx, "SELECT coalesce(created_at, 0)::text, hash FROM "+migrations.Schema+"."+migrations.Table+" ORDER BY id", func(at, hash string) {
			if _, again := rows[at]; again {
				twice = append(twice, "applied twice: the migration of "+at)
			}
			rows[at] = hash
		})
	}); err != nil {
		return check{}, err
	}
	newest := int64(0)
	wrong := twice
	for _, m := range ours {
		at := fmt.Sprint(m.When)
		newest = max(newest, m.When)
		switch hash, there := rows[at]; {
		case !there:
			wrong = append(wrong, "not applied: "+m.Tag)
		case hash != m.Hash:
			wrong = append(wrong, "applied from another file: "+m.Tag)
		}
		delete(rows, at)
	}
	later := 0
	for at := range rows {
		var when int64
		if _, err := fmt.Sscan(at, &when); err == nil && when > newest {
			later++
			continue
		}
		wrong = append(wrong, "unknown: the migration of "+at)
	}
	slices.Sort(wrong)
	if len(wrong) > 0 {
		return check{"journal", failed, short(wrong)}, nil
	}
	detail := fmt.Sprintf("%d migrations, all as in this build", len(ours))
	if later > 0 {
		detail += fmt.Sprintf(", and %d of a later release", later)
	}
	return check{"journal", passed, detail}, nil
}

// each calls fn with the two text columns of every row.
func each(ctx context.Context, tx *tenancy.Tx, sql string, fn func(a, b string), args ...any) error {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			return err
		}
		fn(a, b)
	}
	return rows.Err()
}

// short names the first few.
func short(names []string) string {
	const most = 10
	if len(names) <= most {
		return strings.Join(names, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(names[:most], "; "), len(names)-most)
}
