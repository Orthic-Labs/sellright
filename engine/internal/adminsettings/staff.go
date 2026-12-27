package adminsettings

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func role() reqin.Type { return reqin.Enum("owner", "manager", "staff", "read_only") }

// newPassword is what an account can be created with.
func newPassword() reqin.Type { return adminreq.Text(10, 1024) }

const notEnrolled = "staff member not enrolled in this store"

var errHasAccount = coded(http.StatusConflict, "EXISTING_ACCOUNT_USE_INVITE", "", "this address already has an account — send an invite instead")

// lockMembership makes every change of who works in the store wait for the others. A lock on the member's row is not enough: for
// somebody who is not a member yet there is no row to lock.
func lockMembership(ctx context.Context, tx *tenancy.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "staff-membership:"+tx.StoreID())
	return err
}

// asMember takes the membership lock and then asks again what the caller may do. A demotion that committed while this request
// waited must count.
func asMember(ctx context.Context, tx *tenancy.Tx, c *call) (*auth.StoreAccess, error) {
	if err := lockMembership(ctx, tx); err != nil {
		return nil, err
	}
	now := *c.Store
	err := tx.QueryRow(ctx, "select role::text from admin_user_store where admin_user_id = $1 and store_id = $2", c.Admin.ID, tx.StoreID()).Scan(&now.Role)
	if tenancy.NoRows(err) {
		return nil, refuse(http.StatusForbidden, "no access to store: "+c.Store.Slug)
	}
	if err != nil {
		return nil, err
	}
	return &now, auth.RequireManage(&now)
}

// roleOf locks the member's row; "" is no member.
func roleOf(ctx context.Context, tx *tenancy.Tx, adminID string) (r auth.Role, err error) {
	err = tx.QueryRow(ctx, "select role::text from admin_user_store where admin_user_id = $1 and store_id = $2 for update", adminID, tx.StoreID()).Scan(&r)
	if tenancy.NoRows(err) {
		return "", nil
	}
	return r, err
}

// keepsOwner refuses to take the store's last owner away: nobody could name a new one.
func keepsOwner(ctx context.Context, tx *tenancy.Tx, refusal string) error {
	owners, err := adminreq.Scan(ctx, tx, func(id *string) []any { return []any{id} }, "select admin_user_id::text from admin_user_store where store_id = $1 and role = 'owner' order by admin_user_id for update", tx.StoreID())
	if err == nil && len(owners) <= 1 {
		return refuse(http.StatusConflict, refusal)
	}
	return err
}

// dropInvites ends the invitations a person still holds. One that was kept back must not undo a later change of their role.
func dropInvites(ctx context.Context, tx *tenancy.Tx, adminID string) error {
	_, err := tx.Exec(ctx, "delete from staff_invite where store_id = $1 and accepted_at is null and email = (select email from admin_user where id = $2)", tx.StoreID(), adminID)
	return err
}

// dropIssued ends the open invitations a person sent, once they may not invite any more: one could be to themselves,
// under another address.
func dropIssued(ctx context.Context, tx *tenancy.Tx, adminID string) error {
	_, err := tx.Exec(ctx, `delete from staff_invite i where i.store_id = $1 and i.accepted_at is null and exists (select 1 from audit_log a where a.store_id = $1
		and a.entity = 'staff_invite' and a.entity_id = i.id::text and a.action = 'create' and a.actor = (select email from admin_user where id = $2))`, tx.StoreID(), adminID)
	return err
}

// kindOf reads the kind of an account by "id" or "email"; "" when there is none.
func (s *Service) kindOf(ctx context.Context, sql, value string) (k auth.Kind, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error { return tx.QueryRow(ctx, sql, value).Scan(&k) })
	if tenancy.NoRows(err) {
		return "", nil
	}
	return k, err
}

const (
	kindByID    = "select kind from admin_user where id = $1"
	kindByEmail = "select kind from admin_user where email = $1"
)

func (s *Service) staffAudit(ctx context.Context, tx *tenancy.Tx, c *call, id, action, from, to string, data any) error {
	return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: c.Admin.Email, Entity: "staff", EntityID: id, Action: action, From: from, To: to, Data: data})
}

// Staff is GET /v1/admin/staff.
func (s *Service) Staff() adminreq.Handler {
	type member struct {
		id, email, kind, role string
		created               time.Time
		permissions           *string
	}
	return s.desk.Route(managing("", nil), func(c *call) error {
		var rows []member
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, func(m *member) []any { return []any{&m.id, &m.email, &m.kind, &m.role, &m.created, &m.permissions} },
				`select u.id::text, u.email, u.kind, m.role::text, u.created_at, m.permissions::text from admin_user_store m join admin_user u on u.id = m.admin_user_id where m.store_id = $1
				order by u.created_at, u.id`, tx.StoreID())
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, m := range rows {
			permissions, err := jsval.Canonical(m.permissions)
			if err != nil {
				return err
			}
			if string(permissions) == "null" || permissions == nil {
				permissions = json.RawMessage("{}")
			}
			items[i] = obj{kv("adminUserId", m.id), kv("email", m.email), kv("kind", m.kind), kv("role", m.role), kv("createdAt", jsval.ISO(m.created)), kv("permissions", permissions),
				kv("isYou", m.email == c.Admin.Email)}
		}
		return c.OK(obj{kv("items", items)})
	})
}

// AddStaff is POST /v1/admin/staff: a new account with a first password, or another role for a member. Somebody who has an
// account elsewhere joins only by accepting an invitation.
func (s *Service) AddStaff() adminreq.Handler {
	body := reqin.Shape(field("email", reqin.String(reqin.Email())), field("role", reqin.Default(role(), "staff")), field("password", newPassword()))
	return s.desk.Route(managing("", body), func(c *call) error {
		to, email := auth.Role(c.Body.Text("role")), auth.NormalizeEmail(c.Body.Text("email"))
		if to == auth.RoleOwner {
			if err := auth.RequireOwner(c.Store); err != nil {
				return err
			}
		}
		kind, err := s.kindOf(c.Context(), kindByEmail, email)
		if err != nil {
			return err
		}
		if kind == auth.KindAgent {
			return refuse(http.StatusBadRequest, "agents are created under Agent access")
		}
		hash := auth.HashPassword(c.Body.Text("password")) // slow, so before the lock
		var id string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, err := asMember(ctx, tx, c)
			if err != nil {
				return err
			}
			if to == auth.RoleOwner {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
			}
			created := false
			err = tx.QueryRow(ctx, "select id::text from admin_user where email = $1", email).Scan(&id)
			if tenancy.NoRows(err) {
				created = true
				err = tx.QueryRow(ctx, "insert into admin_user (email, password_hash) values ($1, $2) on conflict (email) do nothing returning id::text", email, hash).Scan(&id)
				if tenancy.NoRows(err) {
					return errHasAccount
				}
			}
			if err != nil {
				return err
			}
			from, err := roleOf(ctx, tx, id)
			if err != nil {
				return err
			}
			if !created && from == "" {
				return errHasAccount
			}
			if from == auth.RoleOwner {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
				if to != auth.RoleOwner {
					if err := keepsOwner(ctx, tx, "cannot demote the last remaining owner"); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, $3::text::admin_role)
				on conflict (admin_user_id, store_id) do update set role = excluded.role`, id, tx.StoreID(), string(to)); err != nil {
				return err
			}
			if err := dropInvites(ctx, tx, id); err != nil {
				return err
			}
			return s.staffAudit(ctx, tx, c, id, "add", "", string(to), obj{kv("email", email)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("adminUserId", id)})
	})
}

// ChangeRole is PATCH /v1/admin/staff/{adminUserId}. Only an owner makes or demotes one.
func (s *Service) ChangeRole() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", reqin.Shape(field("role", role()))), func(c *call) error {
		to := auth.Role(c.Body.Text("role"))
		if to == auth.RoleOwner {
			kind, err := s.kindOf(c.Context(), kindByID, c.ID)
			if err != nil {
				return err
			}
			if kind == auth.KindAgent {
				return refuse(http.StatusBadRequest, "agents cannot be owners")
			}
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, err := asMember(ctx, tx, c)
			if err != nil {
				return err
			}
			from, err := roleOf(ctx, tx, c.ID)
			if err != nil {
				return err
			}
			if to == auth.RoleOwner || from == auth.RoleOwner {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
			}
			if from == auth.RoleOwner && to != auth.RoleOwner {
				if err := keepsOwner(ctx, tx, "cannot demote the last remaining owner"); err != nil {
					return err
				}
			}
			if from == "" {
				return refuse(http.StatusNotFound, notEnrolled)
			}
			if _, err := tx.Exec(ctx, "update admin_user_store set role = $3::text::admin_role where admin_user_id = $1 and store_id = $2", c.ID, tx.StoreID(), string(to)); err != nil {
				return err
			}
			if err := dropInvites(ctx, tx, c.ID); err != nil {
				return err
			}
			if to != auth.RoleOwner && to != auth.RoleManager {
				if err := dropIssued(ctx, tx, c.ID); err != nil {
					return err
				}
			}
			return s.staffAudit(ctx, tx, c, c.ID, "role_change", string(from), string(to), nil)
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// RemoveStaff is DELETE /v1/admin/staff/{adminUserId}. The account stays: its owner may work in other stores.
func (s *Service) RemoveStaff() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", nil), func(c *call) error {
		if c.ID == c.Admin.ID {
			return refuse(http.StatusConflict, "cannot remove your own access")
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, err := asMember(ctx, tx, c)
			if err != nil {
				return err
			}
			from, err := roleOf(ctx, tx, c.ID)
			if err != nil {
				return err
			}
			if from == auth.RoleOwner {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
				if err := keepsOwner(ctx, tx, "cannot remove the last remaining owner"); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, "delete from admin_user_store where admin_user_id = $1 and store_id = $2", c.ID, tx.StoreID()); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from admin_device_token where admin_user_id = $1 and store_id = $2", c.ID, tx.StoreID()); err != nil {
				return err
			}
			if err := dropInvites(ctx, tx, c.ID); err != nil {
				return err
			}
			if err := dropIssued(ctx, tx, c.ID); err != nil {
				return err
			}
			if _, _, err := s.Auth.RevokeAgentTokens(ctx, tx, c.ID); err != nil {
				return err
			}
			if from == "" {
				return nil
			}
			return s.staffAudit(ctx, tx, c, c.ID, "remove", string(from), "", nil)
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}

// permissionKeys are the grants the admin page edits. Others in the column belong to somebody else and are kept.
func permissionKeys() []string {
	return []string{"giftcards", "account_credit", "webhooks", "refunds", "cancel_orders", "releases", "loyalty", "affiliate_payouts", "customer_verification"}
}

func mergePermissions(before obj, sent *reqin.Object) obj {
	out := obj{}
	for _, f := range before {
		if !slices.Contains(permissionKeys(), f.Key) {
			out.Add(f.Key, jsval.Truthy(f.Value))
		}
	}
	for _, k := range permissionKeys() {
		if sent.Flag(k) {
			out.Add(k, true)
		}
	}
	return out
}

// Permit is PUT /v1/admin/staff/{adminUserId}/permissions. The sent map is the whole of the known grants.
func (s *Service) Permit() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", reqin.Shape(field("permissions", reqin.Record(reqin.String(), reqin.Bool())))), func(c *call) error {
		sent := c.Body.Object("permissions")
		for _, k := range sent.Keys() {
			if !slices.Contains(permissionKeys(), k) {
				return refuse(http.StatusBadRequest, "unknown permission key: "+k)
			}
		}
		var after obj
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := asMember(ctx, tx, c); err != nil {
				return err
			}
			var raw *string
			err := tx.QueryRow(ctx, "select permissions::text from admin_user_store where admin_user_id = $1 and store_id = $2 for update", c.ID, tx.StoreID()).Scan(&raw)
			if tenancy.NoRows(err) {
				return refuse(http.StatusNotFound, notEnrolled)
			}
			if err != nil {
				return err
			}
			var before any
			if raw != nil {
				if before, err = reqin.Decode([]byte(*raw)); err != nil {
					return err
				}
			}
			after = mergePermissions(adminreq.Object(before), sent)
			text, err := adminreq.Encoded(after)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update admin_user_store set permissions = $3::text::jsonb where admin_user_id = $1 and store_id = $2", c.ID, tx.StoreID(), text); err != nil {
				return err
			}
			return s.staffAudit(ctx, tx, c, c.ID, "permissions_update", "", "", obj{kv("before", before), kv("after", after)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("adminUserId", c.ID), kv("permissions", after)})
	})
}

// SignOut is POST /v1/admin/staff/{adminUserId}/revoke-sessions. Sessions belong to the person, not to a store, so ending them
// for somebody who also works elsewhere takes the person who runs the installation.
func (s *Service) SignOut() adminreq.Handler {
	return s.desk.Route(managing("adminUserId", nil), func(c *call) error {
		var revoked int64
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, err := asMember(ctx, tx, c)
			if err != nil {
				return err
			}
			var kind auth.Kind
			var target auth.Role
			var installation, elsewhere bool
			err = tx.QueryRow(ctx, `select u.kind, m.role::text, u.is_installation_admin, exists (select 1 from admin_user_store o where o.admin_user_id = u.id and o.store_id <> $2)
				from admin_user_store m join admin_user u on u.id = m.admin_user_id where m.admin_user_id = $1 and m.store_id = $2`, c.ID, tx.StoreID()).Scan(&kind, &target, &installation, &elsewhere)
			if tenancy.NoRows(err) {
				return refuse(http.StatusNotFound, notEnrolled)
			}
			if err != nil {
				return err
			}
			if kind == auth.KindAgent {
				return refuse(http.StatusBadRequest, "use /v1/admin/agents/{id}/rotate for agents")
			}
			runsAll := c.Admin.Kind == auth.KindHuman && c.Admin.IsInstallationAdmin
			if (installation || elsewhere) && c.ID != c.Admin.ID && !runsAll {
				return coded(http.StatusForbidden, "REVOKE_REQUIRES_INSTALLATION_ADMIN", "",
					"this person also has access beyond this store — only an installation administrator can sign them out everywhere")
			}
			if target == auth.RoleOwner && !runsAll {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
			}
			// The account's row before its sessions: whoever changes a password takes them in this order too.
			if _, err := tx.Exec(ctx, "select 1 from admin_user where id = $1 for update", c.ID); err != nil {
				return err
			}
			gone, err := tx.Exec(ctx, "delete from session where admin_user_id = $1", c.ID)
			if err != nil {
				return err
			}
			revoked = gone
			return s.staffAudit(ctx, tx, c, c.ID, "revoke_sessions", "", "", obj{kv("revoked", revoked)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("revoked", revoked)})
	})
}
