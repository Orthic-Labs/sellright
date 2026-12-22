package adminauth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Agent seats: an identity of kind "agent" with a role other than owner, one store, and API tokens. A token is shown once and
// stored as a hash. Rotating or removing a seat revokes its tokens and the sessions bound to them.

const browserSessionTTL = 12 * time.Hour

func managing(param string, body reqin.Type) adminreq.Input {
	in := adminreq.Input{Param: param, Body: body, May: []adminreq.May{adminreq.Manage}}
	if param != "" {
		in.ID = reqin.String(reqin.UUID())
	}
	return in
}

var (
	errNoAgent      = httpx.NewError(http.StatusNotFound, "", "agent not found in this store")
	errTokenInvalid = httpx.NewError(http.StatusUnauthorized, "", "agent token revoked or expired")
)

// lockSeat locks the seat's grant row, which serializes rotate, remove and bootstrap of one agent. Identity is the user's kind.
func lockSeat(ctx context.Context, tx *tenancy.Tx, adminUserID string) (name *string, err error) {
	var kind string
	err = tx.QueryRow(ctx, `select au.kind, au.name from admin_user_store aus join admin_user au on au.id = aus.admin_user_id
		where aus.admin_user_id = $1 and aus.store_id = $2 limit 1 for update of aus`, adminUserID, tx.StoreID()).Scan(&kind, &name)
	if tenancy.NoRows(err) || err == nil && kind != "agent" {
		return nil, errNoAgent
	}
	return name, err
}

func (s *Service) agentRow(ctx context.Context, tx *tenancy.Tx, actor, adminUserID, action string, data any) error {
	return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: actor, Entity: "agent", EntityID: adminUserID, Action: action, Data: data})
}

// Agents is GET /v1/admin/agents.
func (s *Service) Agents() adminreq.Handler {
	return s.desk.Route(managing("", nil), func(c *adminreq.Call) error {
		var seats []auth.AgentSeat
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			seats, err = s.Auth.ListAgentSeats(ctx, tx)
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(seats))
		for i, a := range seats {
			items[i] = obj{kv("id", a.TokenID), kv("adminUserId", a.AdminUserID), kv("name", a.Name), kv("email", a.Email), kv("role", string(a.Role)),
				kv("createdBy", a.CreatedBy), kv("createdAt", jsval.ISO(a.CreatedAt)), kv("lastUsedAt", jsval.ISOOrNil(a.LastUsedAt)), kv("expiresAt", jsval.ISOOrNil(a.ExpiresAt))}
		}
		return c.OK(obj{kv("items", items)})
	})
}

var zoned = reqin.String(reqin.Pattern(`^(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))T(?:(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|(?:[+-](?:[01]\d|2[0-3]):[0-5]\d)))$`))

// CreateAgent is POST /v1/admin/agents.
func (s *Service) CreateAgent() adminreq.Handler {
	body := reqin.Shape(field("name", adminreq.Trimmed(1, 80)), field("role", reqin.Default(reqin.Enum("staff", "manager", "read_only"), "staff")), field("expiresAt", reqin.Optional(zoned)))
	return s.desk.Route(managing("", body), func(c *adminreq.Call) error {
		name, role := c.Body.Text("name"), c.Body.Text("role")
		var exp *time.Time
		if v := c.Body.Ptr("expiresAt"); v != nil {
			t, err := time.Parse(time.RFC3339Nano, *v)
			if err != nil {
				return err
			}
			t = t.UTC().Truncate(time.Millisecond)
			if !t.After(s.nowMS()) {
				return refuse(http.StatusBadRequest, "expiresAt must be in the future")
			}
			exp = &t
		}
		if !auth.AgentRole(auth.Role(role)) {
			return refuse(http.StatusInternalServerError, "agents cannot be owners")
		}
		raw := make([]byte, 4)
		_, _ = rand.Read(raw)
		email := c.Store.Slug + "-agent-" + hex.EncodeToString(raw) + "@agents.invalid"
		var adminUserID, tokenID, token string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if err := tx.QueryRow(ctx, "insert into admin_user (email, password_hash, name, kind) values ($1, null, $2, 'agent') returning id::text", email, "Agent: "+name).Scan(&adminUserID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, $3::text::admin_role)", adminUserID, tx.StoreID(), role); err != nil {
				return err
			}
			if exp == nil {
				exp = s.Auth.DefaultAgentTokenExpiry()
			}
			actor := c.Admin.Email
			var err error
			if tokenID, token, err = s.Auth.MintAgentToken(ctx, tx, adminUserID, name, &actor, exp); err != nil {
				return err
			}
			return s.agentRow(ctx, tx, actor, adminUserID, "create", obj{kv("name", name), kv("email", email), kv("role", role), kv("tokenId", tokenID)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", tokenID), kv("adminUserId", adminUserID), kv("email", email), kv("role", role), kv("token", token)})
	})
}

// RotateAgent is POST /v1/admin/agents/{adminUserId}/rotate: old tokens end, one new token starts, the expiry carries over.
func (s *Service) RotateAgent() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", nil), func(c *adminreq.Call) error {
		var revoked int
		var tokenID, token string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			name, err := lockSeat(ctx, tx, c.ID)
			if err != nil {
				return err
			}
			var expires *time.Time
			if revoked, expires, err = s.Auth.RevokeAgentTokens(ctx, tx, c.ID); err != nil {
				return err
			}
			if expires == nil {
				expires = s.Auth.DefaultAgentTokenExpiry()
			}
			label := "Agent"
			if name != nil {
				label = *name
			}
			label = strings.TrimPrefix(label, "Agent: ")
			actor := c.Admin.Email
			if tokenID, token, err = s.Auth.MintAgentToken(ctx, tx, c.ID, label, &actor, expires); err != nil {
				return err
			}
			return s.agentRow(ctx, tx, actor, c.ID, "rotate", obj{kv("revoked", revoked), kv("tokenId", tokenID)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", tokenID), kv("token", token), kv("revoked", revoked)})
	})
}

// RemoveAgent is DELETE /v1/admin/agents/{adminUserId}. The identity row stays, as an agent without grants, so that audit
// actors still resolve.
func (s *Service) RemoveAgent() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", nil), func(c *adminreq.Call) error {
		var revoked int
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := lockSeat(ctx, tx, c.ID); err != nil {
				return err
			}
			var err error
			if revoked, _, err = s.Auth.RevokeAgentTokens(ctx, tx, c.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from session where admin_user_id = $1", c.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from admin_user_store where admin_user_id = $1 and store_id = $2", c.ID, tx.StoreID()); err != nil {
				return err
			}
			return s.agentRow(ctx, tx, c.Admin.Email, c.ID, "remove", obj{kv("revoked", revoked)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("ok", true), kv("revoked", revoked)})
	})
}

// AgentBrowserSession is POST /v1/admin/agents/browser-session: the agent's bearer token for a cookie session bound to that
// token, 12 hours at most, one live session per token.
func (s *Service) AgentBrowserSession() adminreq.Handler {
	return s.signed(nil, "", func(c *call) error {
		a := c.Admin
		if !a.APIToken || a.APITokenID == nil {
			return refuse(http.StatusForbidden, "browser-session requires an agent API token bearer")
		}
		ctx := c.R.Context()
		retry, err := s.Limiter.AttemptRetryAfter(ctx, s.ClientIP(c.R), "agent-session:"+*a.APITokenID)
		if err != nil {
			return err
		}
		if retry > 0 {
			return refuse(http.StatusTooManyRequests, "too many attempts — try again in "+itoa(retry)+"s")
		}
		if len(a.Stores) == 0 {
			return refuse(http.StatusInternalServerError, "agent without a store")
		}
		var session string
		var ttl float64
		err = s.DB.WithStore(ctx, a.Stores[0].StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := lockSeat(ctx, tx, a.ID); err != nil {
				if err == errNoAgent {
					return errTokenInvalid // the seat went while this request was in flight: the token is dead, not a missing resource
				}
				return err
			}
			var revoked, expires *time.Time
			err := tx.QueryRow(ctx, "select revoked_at, expires_at from admin_api_token where id = $1 and admin_user_id = $2 and store_id = $3 limit 1 for update", *a.APITokenID, a.ID, tx.StoreID()).Scan(&revoked, &expires)
			if tenancy.NoRows(err) || err == nil && revoked != nil {
				return errTokenInvalid
			}
			if err != nil {
				return err
			}
			ttl = float64(browserSessionTTL.Milliseconds())
			if expires != nil {
				ttl = min(ttl, float64(expires.UnixMilli()-s.now().UnixMilli()))
			}
			if ttl <= 0 {
				return errTokenInvalid
			}
			if _, err := tx.Exec(ctx, "delete from session where api_token_id = $1", *a.APITokenID); err != nil {
				return err
			}
			if session, err = s.Auth.CreateAdminSessionTx(ctx, tx, a.ID, ttl, a.APITokenID); err != nil {
				return err
			}
			return s.agentRow(ctx, tx, a.Email, a.ID, "browser_session", obj{kv("ttlMs", int64(ttl))})
		})
		if err != nil {
			return err
		}
		csrf := auth.NewCSRF()
		s.Auth.Config().SetAuthCookies(c.W, c.R, session, csrf)
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("ok", true), kv("csrfToken", csrf), kv("expiresInSeconds", int64(ttl)/1000)})
	})
}
