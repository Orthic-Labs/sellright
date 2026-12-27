// Package storekeys keeps the keys of a store's optional services in store_secret, sealed like the payment keys. They used to be in
// store.config. Until they are moved, a key that is only there still works (#685).
package storekeys

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Name is one key, as store_secret names it.
type Name struct {
	Provider secrets.Provider
	Field    string
}

const mode = "default"

var (
	Listmonk       = Name{"listmonk", "apiToken"}
	SheerIDWebhook = Name{"sheerid", "webhookSecret"}
	SheerIDClient  = Name{"sheerid", "clientSecret"}
	// The two families of forms look a Turnstile key up in different orders, so that a store may have one for each.
	TurnstileSignIn = Name{"turnstile", "signInSecret"}
	TurnstileForms  = Name{"turnstile", "formSecret"}
)

// Open returns the key of the transaction's store, or plain, what store.config has, when none is saved. A saved key that cannot be
// opened is an error: it never falls back.
func Open(ctx context.Context, tx *tenancy.Tx, key secrets.Key, n Name, plain string) (string, error) {
	r, err := secrets.Resolve(ctx, tx, key, secrets.Scope{Provider: n.Provider, Mode: mode, Field: n.Field}, "")
	if err != nil {
		return "", err
	}
	if v := r.Value.Reveal(); v != "" {
		return v, nil
	}
	return plain, nil
}

// Save seals a key for the transaction's store; "" removes it.
func Save(ctx context.Context, tx *tenancy.Tx, key secrets.Key, n Name, value, by string) error {
	if value == "" {
		_, err := tx.Exec(ctx, "DELETE FROM store_secret WHERE store_id = $1 AND provider = $2 AND mode = $3 AND field = $4", tx.StoreID(), string(n.Provider), mode, n.Field)
		return err
	}
	e, err := key.Seal(value, strings.Join([]string{"store", tx.StoreID(), string(n.Provider), mode, n.Field}, ":"))
	if errors.Is(err, secrets.ErrNoMasterKey) {
		return httpx.NewError(http.StatusConflict, "MASTER_KEY_MISSING", "The server has no SELLRIGHT_MASTER_KEY yet, so it cannot keep this key safely. Set it first.")
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO store_secret (store_id, provider, mode, field, key_version, iv, ciphertext, auth_tag, last4, updated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) ON CONFLICT (store_id, provider, mode, field) DO UPDATE SET key_version = excluded.key_version, iv = excluded.iv,
		ciphertext = excluded.ciphertext, auth_tag = excluded.auth_tag, last4 = excluded.last4, updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		tx.StoreID(), string(n.Provider), mode, n.Field, e.V, e.IV, e.CT, e.Tag, secrets.Last4(value), by, time.Now().UTC().Truncate(time.Millisecond))
	return err
}

// Reader opens a key outside a transaction. The zero value only knows what store.config has.
type Reader struct {
	DB  *tenancy.DB
	Key secrets.Key
}

func (r Reader) Open(ctx context.Context, storeID string, n Name, plain string) (v string, err error) {
	if r.DB == nil {
		return plain, nil
	}
	err = r.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		v, err = Open(ctx, tx, r.Key, n, plain)
		return err
	})
	return v, err
}
