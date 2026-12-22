package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Agent seats, issued the same way by the admin API and by the agent-token command. The caller writes the audit row.

// ErrNoAgent: the store has no agent with that id.
var ErrNoAgent = errors.New("agent not found in this store")

// NewAgentEmail is the unused address that identifies a new agent of the store.
func NewAgentEmail(storeSlug string) string {
	raw := make([]byte, 4)
	_, _ = rand.Read(raw)
	return storeSlug + "-agent-" + hex.EncodeToString(raw) + "@agents.invalid"
}

// LockAgentSeat locks the seat's grant row, which serialises rotate, remove and browser sign-in of one agent. Identity is
// the user's kind.
func LockAgentSeat(ctx context.Context, tx *tenancy.Tx, adminID string) (name *string, err error) {
	var kind string
	err = tx.QueryRow(ctx, `SELECT au.kind, au.name FROM admin_user_store aus JOIN admin_user au ON au.id = aus.admin_user_id
		WHERE aus.admin_user_id = $1 AND aus.store_id = $2 LIMIT 1 FOR UPDATE OF aus`, adminID, tx.StoreID()).Scan(&kind, &name)
	if tenancy.NoRows(err) || err == nil && kind != "agent" {
		return nil, ErrNoAgent
	}
	return name, err
}

// CreateAgentSeat adds the agent, its grant in the transaction's store and its first token. A nil expiry is the default.
func (s *Service) CreateAgentSeat(ctx context.Context, tx *tenancy.Tx, email, name, role string, createdBy *string, expiresAt *time.Time) (adminID, tokenID, token string, err error) {
	if err = tx.QueryRow(ctx, "INSERT INTO admin_user (email, password_hash, name, kind) VALUES ($1, NULL, $2, 'agent') RETURNING id::text", email, "Agent: "+name).Scan(&adminID); err != nil {
		return "", "", "", err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ($1, $2, $3::text::admin_role)", adminID, tx.StoreID(), role); err != nil {
		return "", "", "", err
	}
	if expiresAt == nil {
		expiresAt = s.DefaultAgentTokenExpiry()
	}
	tokenID, token, err = s.MintAgentToken(ctx, tx, adminID, name, createdBy, expiresAt)
	return adminID, tokenID, token, err
}

// RotateAgentSeat ends every live token of the agent and starts one. The expiry carries over.
func (s *Service) RotateAgentSeat(ctx context.Context, tx *tenancy.Tx, adminID string, createdBy *string) (revoked int, tokenID, token string, err error) {
	name, err := LockAgentSeat(ctx, tx, adminID)
	if err != nil {
		return 0, "", "", err
	}
	revoked, expires, err := s.RevokeAgentTokens(ctx, tx, adminID)
	if err != nil {
		return 0, "", "", err
	}
	if expires == nil {
		expires = s.DefaultAgentTokenExpiry()
	}
	label := "Agent"
	if name != nil {
		label = *name
	}
	tokenID, token, err = s.MintAgentToken(ctx, tx, adminID, strings.TrimPrefix(label, "Agent: "), createdBy, expires)
	return revoked, tokenID, token, err
}
