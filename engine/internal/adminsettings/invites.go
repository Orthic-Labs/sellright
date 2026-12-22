package adminsettings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const inviteLife = 7 * 24 * time.Hour

func hashed(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (s *Service) adminURL() string {
	if s.AdminURL != "" {
		return strings.TrimRight(s.AdminURL, "/")
	}
	return strings.TrimRight(s.StorefrontURL, "/") + "/admin"
}

// Invites is GET /v1/admin/staff/invites.
func (s *Service) Invites() adminreq.Handler {
	type invite struct {
		id, email, role string
		accepted        *time.Time
		expires         time.Time
	}
	return s.desk.Route(managing("", nil), func(c *call) error {
		var rows []invite
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, func(i *invite) []any { return []any{&i.id, &i.email, &i.role, &i.accepted, &i.expires} },
				"select id::text, email, role::text, accepted_at, expires_at from staff_invite where store_id = $1 order by created_at desc, id desc limit 100", tx.StoreID())
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, v := range rows {
			items[i] = obj{kv("id", v.id), kv("email", v.email), kv("role", v.role), kv("acceptedAt", jsval.ISOOrNil(v.accepted)), kv("expiresAt", jsval.ISO(v.expires))}
		}
		return c.OK(obj{kv("items", items)})
	})
}

// Invite is POST /v1/admin/staff/invites. The link goes to the invited mailbox and to nobody else, the inviter included: whoever
// holds it could open an account in the other person's name. When the mail cannot be sent there is no invitation.
func (s *Service) Invite() adminreq.Handler {
	body := reqin.Shape(field("email", reqin.String(reqin.Email())), field("role", reqin.Default(role(), "staff")))
	return s.desk.Route(managing("", body), func(c *call) error {
		as, email := c.Body.Text("role"), auth.NormalizeEmail(c.Body.Text("email"))
		if as == string(auth.RoleOwner) {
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
		id, token := "", adminreq.RandomHex(32)
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, err := asMember(ctx, tx, c)
			if err != nil {
				return err
			}
			if as == string(auth.RoleOwner) {
				if err := auth.RequireOwner(now); err != nil {
					return err
				}
			}
			member, err := adminreq.Exists(ctx, tx, "select 1 from admin_user_store m join admin_user u on u.id = m.admin_user_id where m.store_id = $1 and u.email = $2 limit 1", tx.StoreID(), email)
			if err != nil {
				return err
			}
			if member {
				return coded(http.StatusConflict, "ALREADY_MEMBER", "", "this person is already a member of this store — change their role under Staff instead")
			}
			if err := tx.QueryRow(ctx, "insert into staff_invite (store_id, email, role, token_hash, expires_at) values ($1, $2, $3::text::admin_role, $4, $5) returning id::text", tx.StoreID(), email, as,
				hashed(token), s.nowMS().Add(inviteLife)).Scan(&id); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "staff_invite", id, "create", obj{kv("email", email), kv("role", as)})
		}); err != nil {
			return err
		}
		from := s.Letters.For(c.Store.Name, nil)
		m := from.StaffInvite(s.adminURL()+"/accept-invite?token="+token, as, c.Admin.Email)
		if err := s.Mail.Send(c.Context(), c.Store.StoreID, delivery.Mail{To: email, From: from.Address(), Subject: m.Subject, Text: m.Text, HTML: m.HTML}); err != nil {
			s.Log.Error("email staffInvite not delivered", "inviteId", id, "err", err)
			// The client may have gone, and the invitation must go all the same.
			if err := s.DB.WithStore(context.WithoutCancel(c.Context()), c.Store.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
				if _, err := tx.Exec(ctx, "delete from staff_invite where id = $1", id); err != nil {
					return err
				}
				return c.Audit(ctx, tx, "staff_invite", id, "discard_undelivered", obj{kv("email", email), kv("role", as)})
			}); err != nil {
				return err
			}
			return coded(http.StatusServiceUnavailable, "INVITE_EMAIL_UNAVAILABLE", "",
				"Invite e-mail could not be sent. Configure e-mail delivery under Settings > Email (or add the person directly with an initial password), then try again.")
		}
		return c.OK(obj{kv("id", id), kv("delivered", true)})
	})
}

type invitation struct {
	id, store, email, role string
	accepted               *time.Time
	expires                time.Time
}

const (
	inviteInvalid = "invite is invalid, already used, or expired"
	credsChanged  = "your credentials changed meanwhile — sign in again and accept"
)

// proof is how an existing account showed that it accepts.
type proof struct {
	account *auth.AdminAccount
	receipt *auth.RecoveryReceipt
	session string // the token of its own session
}

// Accept is POST /v1/admin/staff/accept, open to everybody. The link alone only ever creates an account. An address that has one
// proves itself, by its own session or its current password, and neither its password nor a role it holds changes here.
func (s *Service) Accept() adminreq.Handler {
	text := reqin.Optional(reqin.String())
	body := reqin.Shape(field("token", adminreq.Text(1, 256)), field("password", reqin.Optional(newPassword())), field("currentPassword", reqin.Optional(adminreq.Text(1, 1024))),
		field("totp", text), field("firstName", text), field("lastName", text))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		var inv invitation
		err = s.DB.WithoutStore(r.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "select id::text, store_id::text, email, role::text, accepted_at, expires_at from staff_invite where token_hash = $1", hashed(b.Text("token"))).
				Scan(&inv.id, &inv.store, &inv.email, &inv.role, &inv.accepted, &inv.expires)
		})
		if tenancy.NoRows(err) || err == nil && (inv.accepted != nil || !inv.expires.After(s.now())) {
			return coded(http.StatusConflict, "INVITE_INVALID", "", inviteInvalid)
		}
		if err != nil {
			return err
		}
		account, err := s.Auth.FindAdminByEmail(r.Context(), inv.email)
		if err != nil {
			return err
		}
		if account != nil && account.Kind == auth.KindAgent {
			return refuse(http.StatusBadRequest, "agents cannot accept invites")
		}
		p, hash := &proof{account: account}, ""
		if account != nil {
			if err := s.prove(r, b, inv.email, p); err != nil {
				return err
			}
		} else if b.Text("password") == "" {
			return coded(http.StatusBadRequest, "PASSWORD_REQUIRED", "password", "choose a password (at least 10 characters) to create your account")
		} else {
			hash = auth.HashPassword(b.Text("password"))
		}
		if err := s.DB.WithStore(r.Context(), inv.store, func(ctx context.Context, tx *tenancy.Tx) error { return s.join(ctx, tx, inv, p, hash) }); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, done())
	})
}

func (s *Service) prove(r *http.Request, b *reqin.Object, email string, p *proof) error {
	me, token := auth.PrincipalFrom(r.Context()), auth.AdminToken(r)
	if me == nil && token != "" && !auth.IsAgentToken(token) {
		var err error
		if me, err = s.Auth.ResolveAdmin(r.Context(), token); err != nil {
			return err
		}
	}
	if me != nil && me.Kind == auth.KindHuman && me.Email == email {
		p.session = token
		if !auth.CSRFValid(r) { // the route is open, so nothing before it checked this
			return coded(http.StatusForbidden, "CSRF_INVALID", "", "CSRF token missing or invalid")
		}
		return nil
	}
	if !b.Has("currentPassword") {
		return &adminreq.Detailed{Err: httpx.NewError(http.StatusUnauthorized, "INVITE_SIGN_IN_REQUIRED", "this address already has an account — sign in as it, or confirm its current password, to accept"),
			Extra: obj{kv("existingAccount", true)}}
	}
	ip := s.ClientIP(r)
	retry, err := s.Limiter.ReserveAdminAuthAttempt(r.Context(), ip, email) // the budget of signing in
	if err != nil {
		return err
	}
	if retry > 0 {
		return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many attempts — try again in " + strconv.Itoa(retry) + "s",
			RetryAfter: time.Duration(retry) * time.Second}
	}
	known := false
	if p.account.PasswordHash != nil {
		known, err = s.passwords.Verify(r.Context(), b.Text("currentPassword"), *p.account.PasswordHash)
	} else {
		err = s.passwords.VerifyDummy(r.Context(), b.Text("currentPassword"))
	}
	if errors.Is(err, auth.ErrVerifyBusy) {
		return &httpx.Error{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "sign-in is busy — try again in a moment", RetryAfter: 2 * time.Second}
	}
	if err != nil {
		return err
	}
	second := true
	if p.account.TOTPSecret != "" {
		if second, p.receipt, err = s.secondFactor(r.Context(), p.account.ID, p.account.TOTPSecret, b.Text("totp")); err != nil {
			return err
		}
	}
	if !known || !second {
		return coded(http.StatusUnauthorized, "INVITE_AUTH_FAILED", "", "invalid password or 2FA code")
	}
	return s.Limiter.ClearAdminAuthFailures(r.Context(), ip, email)
}

func same(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// join uses the invitation up and makes the member. What proved the account must still hold in this transaction.
func (s *Service) join(ctx context.Context, tx *tenancy.Tx, inv invitation, p *proof, hash string) error {
	if err := lockMembership(ctx, tx); err != nil {
		return err
	}
	now := s.nowMS()
	claimed, err := tx.Exec(ctx, "update staff_invite set accepted_at = $2 where id = $1 and accepted_at is null and expires_at > $2", inv.id, now)
	if err != nil {
		return err
	}
	if claimed == 0 {
		return coded(http.StatusConflict, "INVITE_INVALID", "", inviteInvalid)
	}
	id := ""
	if p.account != nil {
		id = p.account.ID
		if err := p.current(ctx, tx); err != nil {
			return err
		}
	} else {
		err := tx.QueryRow(ctx, "insert into admin_user (email, password_hash) values ($1, $2) on conflict (email) do nothing returning id::text", auth.NormalizeEmail(inv.email), hash).Scan(&id)
		if tenancy.NoRows(err) {
			return coded(http.StatusConflict, "INVITE_SIGN_IN_REQUIRED", "", "an account for this address was just created — sign in to accept")
		}
		if err != nil {
			return err
		}
	}
	held, err := roleOf(ctx, tx, id)
	if err != nil {
		return err
	}
	if held != "" {
		return coded(http.StatusConflict, "ALREADY_MEMBER", "", "you are already a member of this store; your role is managed under Staff")
	}
	if _, err := tx.Exec(ctx, "insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, $3::text::admin_role)", id, tx.StoreID(), inv.role); err != nil {
		return err
	}
	return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: "invite:" + inv.email, Entity: "staff", EntityID: id, Action: "accept_invite", To: inv.role,
		Data: obj{kv("email", inv.email), kv("inviteId", inv.id), kv("existingAccount", p.account != nil)}})
}

func (p *proof) current(ctx context.Context, tx *tenancy.Tx) error {
	var epoch int
	var hash, totp *string
	err := tx.QueryRow(ctx, "select security_epoch, password_hash, totp_secret from admin_user where id = $1 for update", p.account.ID).Scan(&epoch, &hash, &totp)
	changed := coded(http.StatusConflict, "CREDENTIAL_CHANGED", "", credsChanged)
	if tenancy.NoRows(err) || err == nil && (epoch != p.account.SecurityEpoch || !same(hash, p.account.PasswordHash) || !same(totp, p.account.TOTPVersion)) {
		return changed
	}
	if err != nil {
		return err
	}
	if p.receipt != nil {
		var used *time.Time
		err := tx.QueryRow(ctx, "select used_at from admin_recovery_code where id = $1", p.receipt.ID).Scan(&used)
		if tenancy.NoRows(err) || err == nil && (used == nil || !used.Equal(p.receipt.UsedAt)) {
			return changed
		}
		if err != nil {
			return err
		}
	}
	if p.session != "" {
		live, err := adminreq.Exists(ctx, tx, "select 1 from session where token_hash = $1 and admin_user_id = $2 and expires_at > clock_timestamp() limit 1", hashed(p.session), p.account.ID)
		if err != nil {
			return err
		}
		if !live {
			return coded(http.StatusUnauthorized, "INVITE_SIGN_IN_REQUIRED", "", "session expired — sign in again and accept")
		}
	}
	return nil
}
