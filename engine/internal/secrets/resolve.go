package secrets

import (
	"context"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Provider string

const (
	Stripe Provider = "stripe"
	NMI    Provider = "nmi"
	Sezzle Provider = "sezzle"
	SMTP   Provider = "smtp"
)

type Source string

const (
	FromEnv Source = "env"
	FromDB  Source = "db"
	Unset   Source = "unset"
)

// Scope names one credential field of the transaction's store. Mode is part of the encryption purpose, so a row sealed
// under one spelling of a mode opens only under that spelling.
type Scope struct {
	Provider Provider
	Mode     string
	Field    string
}

type Resolved struct {
	Value  Secret
	Source Source
}

// Resolve applies the one precedence rule for credentials: a value from the environment always wins, and the database
// is read only when the environment has none. A row that does not decrypt is an error, never "unset": treating it as
// unset would silently move a store to another credential.
func Resolve(ctx context.Context, tx *tenancy.Tx, key Key, s Scope, envValue string) (Resolved, error) {
	if envValue != "" {
		return Resolved{Secret(envValue), FromEnv}, nil
	}
	var e Envelope
	err := tx.QueryRow(ctx, `SELECT key_version, iv, ciphertext, auth_tag FROM store_secret
		WHERE store_id = $1 AND provider = $2 AND mode = $3 AND field = $4 LIMIT 1`,
		tx.StoreID(), string(s.Provider), s.Mode, s.Field).Scan(&e.V, &e.IV, &e.CT, &e.Tag)
	if tenancy.NoRows(err) {
		return Resolved{Source: Unset}, nil
	}
	if err != nil {
		return Resolved{}, fmt.Errorf("reading the %s %s credential: %w", s.Provider, s.Field, err)
	}
	v, err := key.Open(e, purposeFor(tx.StoreID(), s))
	if err != nil {
		return Resolved{}, fmt.Errorf("%s %s %s: %w", s.Provider, s.Mode, s.Field, err)
	}
	return Resolved{v, FromDB}, nil
}
