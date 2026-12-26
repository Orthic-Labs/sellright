package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// AgentTokenPrefix marks an agent API token, so no session lookup is ever tried with one.
const AgentTokenPrefix = "sra_"

func IsAgentToken(t string) bool { return strings.HasPrefix(t, AgentTokenPrefix) }

func newAgentToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return AgentTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// AgentRole reports whether an agent may hold the role. Owner is never one.
func AgentRole(r Role) bool { return r == RoleStaff || r == RoleManager || r == RoleReadOnly }

// DefaultAgentTokenExpiry is the expiry of a token minted without one; nil never expires.
func (s *Service) DefaultAgentTokenExpiry() *time.Time {
	if s.cfg.AgentTokenTTLDays <= 0 {
		return nil
	}
	t := s.nowMS().Add(time.Duration(s.cfg.AgentTokenTTLDays) * 24 * time.Hour)
	return &t
}

// MintAgentToken stores a new token for the transaction's store and returns the raw value once.
func (s *Service) MintAgentToken(ctx context.Context, tx *tenancy.Tx, adminID, name string, createdBy *string, expiresAt *time.Time) (id, token string, err error) {
	token = newAgentToken()
	err = tx.QueryRow(ctx, "INSERT INTO admin_api_token (admin_user_id, store_id, name, created_by, expires_at, token_hash) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id::text",
		adminID, tx.StoreID(), name, createdBy, expiresAt, hashToken(token)).Scan(&id)
	if err != nil {
		return "", "", err
	}
	return id, token, nil
}

// RevokeAgentTokens revokes every live token of one agent in the transaction's store and deletes the sessions bound to
// them. expiresAt is the revoked token's expiry, which a rotation carries over.
func (s *Service) RevokeAgentTokens(ctx context.Context, tx *tenancy.Tx, adminID string) (revoked int, expiresAt *time.Time, err error) {
	rows, err := tx.Query(ctx, "UPDATE admin_api_token SET revoked_at = $1 WHERE admin_user_id = $2 AND store_id = $3 AND revoked_at IS NULL RETURNING id::text, expires_at",
		s.nowMS(), adminID, tx.StoreID())
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		var expires *time.Time
		if err := rows.Scan(&id, &expires); err != nil {
			return 0, nil, err
		}
		if len(ids) == 0 {
			expiresAt = expires
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	for _, id := range ids {
		if _, err := tx.Exec(ctx, "DELETE FROM session WHERE api_token_id = $1", id); err != nil {
			return 0, nil, err
		}
	}
	return len(ids), expiresAt, nil
}

// AgentSeat is one live agent token of a store.
type AgentSeat struct {
	TokenID, AdminUserID, Name, Email string
	Role                              Role
	CreatedBy                         *string
	LastUsedAt, ExpiresAt             *time.Time
	CreatedAt                         time.Time
}

func (s *Service) ListAgentSeats(ctx context.Context, tx *tenancy.Tx) ([]AgentSeat, error) {
	rows, err := tx.Query(ctx, `SELECT t.id::text, t.admin_user_id::text, t.name, au.email, aus.role::text, t.created_by, t.last_used_at, t.expires_at, t.created_at
	  FROM admin_api_token t
	  JOIN admin_user au ON au.id = t.admin_user_id
	  JOIN admin_user_store aus ON aus.admin_user_id = t.admin_user_id AND aus.store_id = t.store_id
	 WHERE t.store_id = $1 AND t.revoked_at IS NULL
	 ORDER BY t.created_at, t.id`, tx.StoreID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentSeat{}
	for rows.Next() {
		var a AgentSeat
		if err := rows.Scan(&a.TokenID, &a.AdminUserID, &a.Name, &a.Email, &a.Role, &a.CreatedBy, &a.LastUsedAt, &a.ExpiresAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const resolveAgentSQL = `SELECT t.id::text, t.expires_at, au.id::text, au.email, au.kind,
       st.id::text, st.slug, st.name, st.currency, st.tax_rate, st.shipping_taxable, aus.role::text, aus.permissions, coalesce(st.config->'selling' = 'false', false),
       coalesce(st.config->'portfolio' = 'true' or st.config->'selling' = 'false', false)
  FROM admin_api_token t
  JOIN admin_user au ON au.id = t.admin_user_id
  JOIN admin_user_store aus ON aus.admin_user_id = t.admin_user_id AND aus.store_id = t.store_id
  JOIN store st ON st.id = t.store_id
 WHERE t.token_hash = $1 AND t.revoked_at IS NULL LIMIT 1`

// ResolveAgentByToken returns the agent of an API token with its real role and permissions. Unknown, revoked, expired,
// not an agent, or an owner grant all resolve to nil.
func (s *Service) ResolveAgentByToken(ctx context.Context, token string) (*AdminPrincipal, error) {
	var out *AdminPrincipal
	err := s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		var expires *time.Time
		var st StoreAccess
		var permissions json.RawMessage
		p := AdminPrincipal{APIToken: true}
		err := tx.QueryRow(ctx, resolveAgentSQL, hashToken(token)).Scan(&id, &expires, &p.ID, &p.Email, &p.Kind,
			&st.StoreID, &st.Slug, &st.Name, &st.Currency, &st.TaxRate, &st.ShippingTaxable, &st.Role, &permissions, &st.SellsNothing, &st.Portfolio)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if (expires != nil && millis(*expires) <= millis(s.now())) || p.Kind != KindAgent || !AgentRole(st.Role) {
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE admin_api_token SET last_used_at = $1 WHERE id = $2 AND (last_used_at IS NULL OR last_used_at < now() - interval '5 minutes')", s.nowMS(), id); err != nil {
			return err
		}
		st.Permissions = notNull(permissions)
		p.APITokenID, p.Stores, out = &id, []StoreAccess{st}, &p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
