package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// SetupClaimTTL is how long a claim link works.
const SetupClaimTTL = 7 * 24 * time.Hour

// ErrSetupAlreadyClaimed: the installation has an admin, so the setup surface no longer exists. "Has any admin", not
// "has an installation admin": an upgraded install has admins before any is flagged.
var ErrSetupAlreadyClaimed = errors.New("not found")

// HashSetupClaimToken is the stored form of a claim token.
func HashSetupClaimToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

type unscoped interface {
	WithoutStore(context.Context, func(context.Context, *tenancy.Tx) error) error
}

// ClaimedSQL finds a row when a person has an account here. An agent seat may exist before the owner does (the store is being
// prepared for them) and owns nothing.
const ClaimedSQL = "SELECT 1 FROM admin_user WHERE kind <> 'agent' LIMIT 1"

// IssueSetupClaimToken deletes every unused claim token and stores a new one, so at most one link is live. The raw token
// is returned once; only its hash is stored.
func IssueSetupClaimToken(ctx context.Context, db unscoped, now time.Time) (token string, expiresAt time.Time, err error) {
	var claimed bool
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var one int
		err := tx.QueryRow(ctx, ClaimedSQL).Scan(&one)
		if tenancy.NoRows(err) {
			return nil
		}
		claimed = err == nil
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	if claimed {
		return "", time.Time{}, ErrSetupAlreadyClaimed
	}
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	token = hex.EncodeToString(raw)
	expiresAt = now.UTC().Truncate(time.Millisecond).Add(SetupClaimTTL)
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM setup_claim_token WHERE used_at IS NULL"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO setup_claim_token (token_hash, expires_at) VALUES ($1, $2)", HashSetupClaimToken(token), expiresAt)
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, expiresAt, nil
}
