package adminsystem

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// RegisterDevice is POST /v1/admin/devices. A device belongs to the session that registered it, so signing out, revoking or
// removing the admin deletes it with the session; a token without a session cannot register one. The owner, membership and
// session rows are read FOR SHARE in that order, which is the order credential changes lock them: a registration racing a
// removal either lands before it and is cascaded away, or sees no row.
func (s *Service) RegisterDevice() adminreq.Handler {
	body := reqin.Shape(field("token", adminreq.Text(32, 400)), field("kind", reqin.Optional(reqin.Enum("apns", "live_activity"))),
		field("environment", reqin.Optional(reqin.Enum("production", "sandbox"))),
		field("topics", reqin.Optional(reqin.Array(reqin.String(), reqin.Min(1), reqin.Max(20)))))
	return s.desk.Route(adminreq.Input{Body: body}, func(c *call) error {
		topics := []string{"order.paid"}
		if c.Body.Has("topics") {
			topics = adminreq.Texts(c.Body.List("topics"))
		}
		environment, kind := s.APNSDefault, "apns"
		if c.Body.Has("environment") {
			environment = c.Body.Text("environment")
		}
		if c.Body.Has("kind") {
			kind = c.Body.Text("kind")
		}
		if c.Admin.SessionID == "" {
			return coded(http.StatusForbidden, "SESSION_REQUIRED", "", "devices register from a signed-in session")
		}
		err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if ok, err := adminreq.Exists(ctx, tx, "select 1 from admin_user where id = $1 for share", c.Admin.ID); err != nil || !ok {
				return adminreq.OrElse(err, refuse(http.StatusUnauthorized, "account removed"))
			}
			if ok, err := adminreq.Exists(ctx, tx, "select 1 from admin_user_store where admin_user_id = $1 and store_id = $2 for share", c.Admin.ID, c.Store.StoreID); err != nil || !ok {
				return adminreq.OrElse(err, refuse(http.StatusUnauthorized, "store access revoked"))
			}
			if ok, err := adminreq.Exists(ctx, tx, `select 1 from session where id = $1 and admin_user_id = $2 and expires_at > clock_timestamp() for share`, c.Admin.SessionID, c.Admin.ID); err != nil || !ok {
				return adminreq.OrElse(err, refuse(http.StatusUnauthorized, "invalid or expired session"))
			}
			// The token is unique across the table: the same phone registering again, or another operator on a shared
			// phone, takes the row over. Otherwise a handed-over device would keep pushing to its previous owner.
			_, err := tx.Exec(ctx, `insert into admin_device_token (store_id, admin_user_id, token, kind, environment, topics, session_id) values ($1, $2, $3, $4, $5, $6, $7)
				on conflict (token) do update set store_id = $1, admin_user_id = $2, kind = $4, environment = $5, topics = $6, session_id = $7, last_seen_at = $8`,
				c.Store.StoreID, c.Admin.ID, c.Body.Text("token"), kind, environment, topics, c.Admin.SessionID, s.nowMS())
			return err
		})
		if err != nil {
			return err
		}
		return c.OK(obj{kv("ok", true), kv("topics", topics)})
	})
}

// UnregisterDevice is DELETE /v1/admin/devices/{token}. It is idempotent, and it only ever touches the caller's own devices:
// signing out of one phone must not silence a colleague's by guessing its token.
func (s *Service) UnregisterDevice() adminreq.Handler {
	return s.desk.Route(adminreq.Input{Param: "token"}, func(c *call) error {
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "delete from admin_device_token where token = $1 and admin_user_id = $2", c.ID, c.Admin.ID)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("ok", true)})
	})
}
