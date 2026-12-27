package account

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// Anyone can register somebody else's address and wait. The first proof of the mailbox must end what they set up.
func TestProvingTheMailboxEndsWhatCameBefore(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	id := testdb.Store(t, owner, "account-takeover", "{}")
	cfg, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Deps: Deps{DB: db, Auth: auth.New(cfg, db, slog.New(slog.NewTextHandler(io.Discard, nil)))}}
	st := &stores.Store{ID: id}
	for _, c := range []struct {
		name                     string
		verified, signedIn       bool
		password, sessions, link int
	}{
		{"registered by a stranger", false, false, 0, 1, 0},
		{"registered in this browser", false, true, 1, 2, 1},
		{"proven before", true, false, 1, 2, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var customerID string
			email := hash(c.name)[:12] + "@example.com"
			if err := owner.QueryRow(t.Context(), "INSERT INTO customer (store_id, email, email_verified, password_hash) VALUES ($1, $2, $3, 'set before') RETURNING id::text", id, email, c.verified).Scan(&customerID); err != nil {
				t.Fatal(err)
			}
			session := "session of " + c.name
			if _, err := owner.Exec(t.Context(), "INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ($1, $2, $3, '2090-01-01')", id, customerID, hash(session)); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.Exec(t.Context(), "INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at) VALUES ($1, $2, 'email_change', $3, '2090-01-01')", id, customerID, hash("change "+c.name)); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/", nil)
			if c.signedIn {
				r.Header.Set("Authorization", "Bearer "+session)
			}
			if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
				who, err := customer(ctx, tx, true, "id = $2", customerID)
				if err != nil {
					return err
				}
				_, err = s.redeemed(ctx, tx, r, st, who)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var password, sessions, link int
			var verified bool
			if err := owner.QueryRow(t.Context(), `SELECT (password_hash IS NOT NULL)::int, (SELECT count(*) FROM session WHERE customer_id = c.id),
				(SELECT count(*) FROM customer_token WHERE customer_id = c.id AND used_at IS NULL), email_verified FROM customer c WHERE id = $1`, customerID).Scan(&password, &sessions, &link, &verified); err != nil {
				t.Fatal(err)
			}
			if password != c.password || sessions != c.sessions || link != c.link || !verified {
				t.Errorf("password %d, sessions %d, open links %d, verified %v; want %d, %d, %d, true", password, sessions, link, verified, c.password, c.sessions, c.link)
			}
		})
	}
}

// The code has a million values and no secret beside it, so its guesses are counted where they are made.
func TestACodeDiesAfterEightWrongGuesses(t *testing.T) {
	db, owner := testdb.Open(t, "4"), testdb.Owner(t)
	id := testdb.Store(t, owner, "account-code", "{}")
	var customerID string
	if err := owner.QueryRow(t.Context(), "INSERT INTO customer (store_id, email) VALUES ($1, 'code@example.com') RETURNING id::text", id).Scan(&customerID); err != nil {
		t.Fatal(err)
	}
	if err := db.WithStore(t.Context(), id, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, _, err := mintMagicLink(ctx, tx, customerID, 15); err != nil {
			return err
		}
		for n := 1; n <= codeTries; n++ {
			if err := missedCode(ctx, tx, customerID); err != nil {
				return err
			}
			var alive, link bool
			if err := tx.QueryRow(ctx, "SELECT payload->>'codeHash' IS NOT NULL, used_at IS NULL FROM customer_token WHERE customer_id = $1", customerID).Scan(&alive, &link); err != nil {
				return err
			}
			if alive != (n < codeTries) || !link {
				t.Errorf("after %d guesses the code lives: %v, the link: %v", n, alive, link)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
