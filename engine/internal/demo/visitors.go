package demo

// The visitor tenants of visitors.mjs: who a token is, and how a sandbox is removed.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const baselineStore = "de000000-0000-4000-8000-000000000001"

var (
	visitorSlug  = re(`^demo-v-[a-f0-9]{32}$`)
	visitorToken = re(`^[a-f0-9]{64}$`)
	tableName    = re(`^[a-z_]+$`)
)

type visitor struct {
	id, slug, token, csrf, adminID, expiresAt, csrfHash string
	site                                                string // shop, portfolio or prints
}

type tenant struct {
	id        string
	session   bool // a visitor's, not the baseline
	expiresAt time.Time
}

// scoped is one transaction of a store with the demo's statement timeout.
func (d *Demo) scoped(ctx context.Context, storeID string, fn func(context.Context, *tenancy.Tx) error) error {
	return d.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '10000ms'"); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil, absent:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

// ensureBaseline gives a new, empty demo database its one permanent store. Any other database is left as it is, and
// assertDatabase then decides whether it may be served.
func (d *Demo) ensureBaseline(ctx context.Context) error {
	stores, err := d.db.Stores(ctx)
	if err != nil || len(stores) > 0 {
		return err
	}
	return d.scoped(ctx, baselineStore, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO store(id,slug,name,currency,config) VALUES($1,'demo','SellRight Demo','USD',$2::jsonb) ON CONFLICT DO NOTHING`, baselineStore,
			`{"demo":true,"hostnames":["demo.sellright.cc","localhost","127.0.0.1"],"storefrontUrl":"https://demo.sellright.cc","payments":{"stripe":false,"nmi":false,"sezzle":false,"cod":false,"manual":false}}`)
		return err
	})
}

// assertDatabase holds every store to the demo's shape: a marked baseline, and nothing but visitor tenants beside it,
// none with a way to take money. It runs at start, on every readiness probe and before cleanup.
func (d *Demo) assertDatabase(ctx context.Context) ([]tenant, error) {
	rows, err := d.db.Stores(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]tenant, len(rows))
	baseline := false
	for i, s := range rows {
		config, err := parseJSON(s.Config)
		if err != nil {
			return nil, errors.New("Unsafe demo store")
		}
		baseline = baseline || s.ID == baselineStore && s.Slug == "demo" && get(config, "demo") == true
		if get(config, "demo") != true {
			return nil, errors.New("Unsafe demo store")
		}
		var methods []any
		switch p := get(config, "payments").(type) {
		case *object:
			for _, v := range p.m {
				methods = append(methods, v)
			}
		case []any:
			methods = p
		}
		if slices.ContainsFunc(methods, truthy) {
			return nil, errors.New("Unsafe demo store")
		}
		out[i] = tenant{id: s.ID, session: get(config, "demoSession") == 1.0}
		text, _ := get(config, "expiresAt").(string)
		at, ok := expiry(text)
		out[i].expiresAt = at
		if s.ID != baselineStore && (!visitorSlug.MatchString(s.Slug) || !out[i].session || !ok) {
			return nil, errors.New("Unexpected demo tenant")
		}
	}
	if !baseline {
		return nil, errors.New("Missing demo baseline")
	}
	return out, nil
}

// visitorFor finds the live visitor a token belongs to; nil when there is none.
func (d *Demo) visitorFor(ctx context.Context, token string) (v *visitor, err error) {
	if !visitorToken.MatchString(token) {
		return nil, nil
	}
	err = d.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var found visitor
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT s.id::text,s.slug,s.config,a.id::text
    FROM session se JOIN admin_user a ON a.id=se.admin_user_id
    JOIN admin_user_store m ON m.admin_user_id=a.id JOIN store s ON s.id=m.store_id
    WHERE se.token_hash=$1 AND se.expires_at>now() AND s.config->>'demoSession'='1'`, sha(token)).Scan(&found.id, &found.slug, &raw, &found.adminID)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		config, err := parseJSON(raw)
		if err != nil {
			return err
		}
		found.expiresAt, _ = get(config, "expiresAt").(string)
		found.csrfHash, _ = get(config, "csrfHash").(string)
		if at, ok := expiry(found.expiresAt); !ok || !at.After(d.now()) {
			return nil
		}
		found.token, found.site = token, shopSite
		if get(config, "portfolio") == true {
			if found.site = portfolioSite; get(config, "selling") != false {
				found.site = printsSite
			}
		}
		v = &found
		return nil
	})
	return v, err
}

var bearerShape = re(`(?i)^Bearer[ \t]+([^ \t]+)$`)

// resolveAuth: an Authorization header owns the answer even when it fails; a bad bearer never adopts a cookie.
func (d *Demo) resolveAuth(ctx context.Context, h headers, cookieToken string) (bearer bool, v *visitor, err error) {
	token := cookieToken
	if authorization, ok := h("authorization"); ok {
		bearer, token = true, ""
		if m := bearerShape.FindStringSubmatch(authorization); m != nil {
			token = m[1]
		}
	}
	v, err = d.visitorFor(ctx, token)
	return bearer, v, err
}

// revoke ends this credential only. The sandbox stays until it expires.
func (d *Demo) revoke(ctx context.Context, v *visitor) error {
	return d.scoped(ctx, v.id, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM session WHERE token_hash=$1 AND admin_user_id=$2", sha(v.token), v.adminID)
		return err
	})
}

// deletionOrder puts every table before the ones it refers to.
func deletionOrder(tables []string, edges [][2]string) ([]string, error) {
	left := map[string]bool{}
	var names []string
	for _, t := range tables {
		if !left[t] {
			left[t] = true
			names = append(names, t)
		}
	}
	var out []string
	for len(left) > 0 {
		var leaves []string
		for _, parent := range names {
			if left[parent] && !slices.ContainsFunc(edges, func(e [2]string) bool { return e[1] == parent && e[0] != parent && left[e[0]] }) {
				leaves = append(leaves, parent)
			}
		}
		if leaves == nil {
			return nil, errors.New("Demo cleanup schema has a dependency cycle")
		}
		for _, t := range leaves {
			delete(left, t)
		}
		out = append(out, leaves...)
	}
	return out, nil
}

func column(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (out [][2]string, err error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p [2]string
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// remove deletes one visitor's sandbox, and refuses anything that is not one.
func (d *Demo) remove(ctx context.Context, id string) error {
	if id == baselineStore {
		return errors.New("Cannot remove baseline")
	}
	return d.scoped(ctx, id, func(ctx context.Context, tx *tenancy.Tx) error {
		var slug string
		var raw []byte
		err := tx.QueryRow(ctx, "SELECT slug,config FROM store WHERE id=$1 FOR UPDATE", id).Scan(&slug, &raw)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		config, err := parseJSON(raw)
		if err != nil || get(config, "demoSession") != 1.0 || get(config, "demo") != true || !visitorSlug.MatchString(slug) {
			return errors.New("Refusing non-visitor cleanup")
		}
		columns, err := column(ctx, tx, "SELECT table_name,column_name FROM information_schema.columns WHERE table_schema='public' AND column_name='store_id'")
		if err != nil {
			return err
		}
		edges, err := column(ctx, tx, `SELECT a.relname,b.relname FROM pg_constraint f
      JOIN pg_class a ON a.oid=f.conrelid JOIN pg_class b ON b.oid=f.confrelid
      WHERE f.contype='f' AND f.connamespace='public'::regnamespace`)
		if err != nil {
			return err
		}
		names := make([]string, len(columns))
		for i, c := range columns {
			names[i] = c[0]
		}
		tables, err := deletionOrder(names, edges)
		if err != nil {
			return err
		}
		adminID, _ := get(config, "adminId").(string)
		if _, err := tx.Exec(ctx, "DELETE FROM session WHERE admin_user_id=$1", adminID); err != nil {
			return err
		}
		for _, table := range tables {
			if !tableName.MatchString(table) {
				return errors.New("Unexpected demo schema identifier")
			}
			// The name comes from the catalog and has just been checked; it cannot be a bound parameter.
			if _, err := tx.Exec(ctx, `DELETE FROM "`+table+`" WHERE store_id=$1`, id); err != nil {
				return fmt.Errorf("demo cleanup of %s: %w", table, err)
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM admin_user WHERE id=$1 AND email=$2", adminID, slug+"@demo.invalid"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM store WHERE id=$1", id)
		return err
	})
}

// clean removes every expired visitor. Each removal waits for that visitor's requests.
func (d *Demo) clean(ctx context.Context) error {
	defer d.locks.lock("provision")()
	tenants, err := d.assertDatabase(ctx)
	if err != nil {
		return err
	}
	for _, t := range tenants {
		if t.session && !t.expiresAt.After(d.now()) {
			unlock := d.locks.lock(t.id)
			err := d.remove(ctx, t.id)
			unlock()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// bounded refuses a mutation once a sandbox has grown to its limit.
func (d *Demo) bounded(ctx context.Context, v *visitor) error {
	return d.scoped(ctx, v.id, func(ctx context.Context, tx *tenancy.Tx) error {
		var n [7]int
		err := tx.QueryRow(ctx, `SELECT
    (SELECT count(*) FROM "order")::int,(SELECT count(*) FROM cart)::int,
    (SELECT count(*) FROM promotion)::int,(SELECT count(*) FROM audit_log)::int,
    (SELECT count(*) FROM product)::int,(SELECT count(*) FROM product_variant)::int,(SELECT count(*) FROM blog_post)::int`).
			Scan(&n[0], &n[1], &n[2], &n[3], &n[4], &n[5], &n[6])
		if err != nil {
			return err
		}
		for i, limit := range []int{25, 50, 25, 250, 20, 60, 20} {
			if n[i] >= limit {
				return errors.New("This demo has reached its activity limit. Reset your demo to continue.")
			}
		}
		return nil
	})
}
