package adminsystem

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The whole setup surface exists only while no admin_user row does. An observer must not tell "claimed" from "no such route",
// so every refusal here is the same 404.
const notFound = "not found"

func (s *Service) anyAdmin(ctx context.Context) (found bool, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		found, err = adminreq.Exists(ctx, tx, auth.ClaimedSQL)
		return err
	})
	return found, err
}

// SetupStatus is GET /v1/setup/status.
func (s *Service) SetupStatus() adminreq.Handler {
	return open(func(w http.ResponseWriter, r *http.Request) error {
		if claimed, err := s.anyAdmin(r.Context()); err != nil || claimed {
			return adminreq.OrElse(err, refuse(http.StatusNotFound, notFound))
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("claimed", false)})
	})
}

func claimHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// SetupClaim is POST /v1/setup/claim. Every request spends one of the address's attempts, a failed one included: a bad token
// answers exactly like a missing route, so there is no failure to count. The token is redeemed by one UPDATE; of any number of
// requests that carry it at once, one finds the row.
func (s *Service) SetupClaim() adminreq.Handler {
	body := reqin.Shape(field("token", reqin.String(reqin.Min(1))), field("email", reqin.String(reqin.Email())), field("name", adminreq.Text(1, 200)),
		field("password", adminreq.Text(12, 1024)))
	return open(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		retry, err := s.Limiter.AttemptRetryAfter(r.Context(), s.ClientIP(r), "setup:claim")
		if err != nil {
			return err
		}
		if retry > 0 {
			return coded(http.StatusTooManyRequests, "RATE_LIMITED", "", "too many attempts — try again in "+strconv.Itoa(retry)+"s")
		}
		if claimed, err := s.anyAdmin(r.Context()); err != nil || claimed {
			return adminreq.OrElse(err, refuse(http.StatusNotFound, notFound))
		}
		name := jsnum.Trim(b.Text("name"))
		if name == "" {
			return refuse(http.StatusNotFound, notFound)
		}
		email := auth.NormalizeEmail(b.Text("email"))
		hash := auth.HashPassword(b.Text("password")) // outside the transaction: it is CPU only
		var adminID, slug string
		err = s.DB.WithoutStore(r.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
			// Claims run one at a time, and each looks again for an admin once it holds the lock: of any two requests one
			// claims and the other gets the answer of a used link.
			if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended('setup-claim', 0))"); err != nil {
				return err
			}
			if taken, err := adminreq.Exists(ctx, tx, auth.ClaimedSQL); err != nil || taken {
				return adminreq.OrElse(err, refuse(http.StatusNotFound, notFound))
			}
			claimed, err := tx.Exec(ctx, "update setup_claim_token set used_at = $2 where token_hash = $1 and used_at is null and expires_at > $2", claimHash(b.Text("token")), s.nowMS())
			if err != nil {
				return err
			}
			if claimed == 0 {
				return refuse(http.StatusNotFound, notFound)
			}
			var storeID string
			err = tx.QueryRow(ctx, `select store.id::text, store.slug from store where not exists (select 1 from admin_user_store m join admin_user u on u.id = m.admin_user_id
				where m.store_id = store.id and u.kind <> 'agent') order by store.slug limit 1 for update of store skip locked`).Scan(&storeID, &slug)
			switch {
			case err == nil:
				if _, err := tx.Exec(ctx, `update store set config = coalesce(config, '{}'::jsonb) || '{"published": false}'::jsonb where id = $1`, storeID); err != nil {
					return err
				}
			case tenancy.NoRows(err):
				raw := make([]byte, 4)
				_, _ = rand.Read(raw)
				if err := tx.QueryRow(ctx, `insert into store (slug, name, config) values ($1, 'My Store', '{"published": false}'::jsonb) returning id::text, slug`, "store-"+hex.EncodeToString(raw)).Scan(&storeID, &slug); err != nil {
					return err
				}
			default:
				return err
			}
			if err := tx.QueryRow(ctx, "insert into admin_user (email, name, password_hash, is_installation_admin) values ($1, $2, $3, true) returning id::text", email, name, hash).Scan(&adminID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, 'owner')", adminID, storeID); err != nil {
				return err
			}
			// audit_log is row-secured by store, and this transaction began without one.
			if _, err := tx.Exec(ctx, "select set_config('app.current_store', $1, true)", storeID); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "insert into audit_log (store_id, actor, entity, entity_id, action) values ($1, $2, 'installation', $3, 'claim')", storeID, email, adminID)
			return err
		})
		if err != nil {
			return err
		}
		token, err := s.Auth.CreateAdminSession(r.Context(), adminID)
		if err != nil {
			return err
		}
		csrf := auth.NewCSRF()
		s.Auth.Config().SetAuthCookies(w, r, token, csrf)
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("token", token), kv("csrfToken", csrf), kv("storeSlug", slug)})
	})
}
