package tenancy

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
)

// StoreRow is one row of the tenant registry. The store table carries no row-level security: it is what a request is
// resolved against before any store context exists.
type StoreRow struct {
	ID, Slug, Name, Currency string
	TaxRate                  int
	TaxInclusive             bool
	ShippingTaxable          bool
	Config                   json.RawMessage
}

const storeColumns = "id::text, slug, name, currency, tax_rate, tax_inclusive, shipping_taxable, config"

func scanStore(row pgx.CollectableRow) (StoreRow, error) {
	var s StoreRow
	err := row.Scan(&s.ID, &s.Slug, &s.Name, &s.Currency, &s.TaxRate, &s.TaxInclusive, &s.ShippingTaxable, &s.Config)
	return s, err
}

// StoreBySlug returns nil when no store has that slug.
func (db *DB) StoreBySlug(ctx context.Context, slug string) (*StoreRow, error) {
	rows, err := db.registryQuery(ctx, "SELECT "+storeColumns+" FROM store WHERE slug = $1 LIMIT 1", slug)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Stores returns the whole registry, for host matching.
func (db *DB) Stores(ctx context.Context) ([]StoreRow, error) {
	return db.registryQuery(ctx, "SELECT "+storeColumns+" FROM store")
}

func (db *DB) registryQuery(ctx context.Context, sql string, args ...any) ([]StoreRow, error) {
	conn, err := db.acquire(ctx, db.requests)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStore)
}

// MigrationLastApplied returns the created_at of the newest applied migration in the journal table, or nil when the
// table is absent or empty. The runtime role usually cannot read the journal itself, so it asks the probe function
// installed by migration 0095 first.
func (db *DB) MigrationLastApplied(ctx context.Context, schema, table string) (*int64, error) {
	var last *int64
	// The probe serves the drizzle schema only; a plugin's journal is read with the caller's own rights.
	if schema == "drizzle" {
		err := db.requests.QueryRow(ctx, "SELECT public.sellright_migration_last_applied($1, $2)", schema, table).Scan(&last)
		if err == nil {
			return last, nil
		}
		if code := SQLState(err); code != "42883" && code != "42501" { // undefined_function, insufficient_privilege
			return nil, err
		}
	}
	ident := pgx.Identifier{schema, table}.Sanitize()
	var reg *string
	if err := db.requests.QueryRow(ctx, "SELECT to_regclass($1)::text", ident).Scan(&reg); err != nil || reg == nil {
		return nil, err
	}
	err := db.requests.QueryRow(ctx, "SELECT max(created_at) FROM "+ident).Scan(&last)
	return last, err
}
