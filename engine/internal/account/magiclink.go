package account

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type magicPolicy struct {
	enabled bool
	minutes float64
	path    string // where the storefront redeems the link
}

func (s *Service) magicPolicy(config json.RawMessage) magicPolicy {
	p := magicPolicy{s.cfg.MagicLink, s.cfg.MagicLinkMinutes, s.cfg.MagicLinkPath}
	if b, ok := storeAuth(config, "magicLink").(bool); ok {
		p.enabled = b
	}
	if n, ok := storeAuth(config, "magicLinkTtlMinutes").(float64); ok && n > 0 {
		p.minutes = n
	}
	if t, ok := jsval.Trimmed(storeAuth(config, "magicLinkPath")); ok {
		p.path = t
	}
	if !strings.HasPrefix(p.path, "/") {
		p.path = "/" + p.path
	}
	return p
}

func errMagicOff() error {
	return fail(http.StatusConflict, "MAGIC_LINK_DISABLED", "magic-link sign-in is not enabled for this store")
}

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)
var codeFiller = regexp.MustCompile(`[` + jsval.SpaceClass + `-]`)

// normalizeCode takes "123 456" as typed; "" cannot be a code.
func normalizeCode(typed string) string {
	if d := codeFiller.ReplaceAllString(typed, ""); sixDigits.MatchString(d) {
		return d
	}
	return ""
}

func hashCode(customerID, code string) string {
	return hash("magic-link-code:" + customerID + ":" + code)
}

// mintMagicLink stores one token row that both the link and the code redeem, so using either burns both. An earlier code
// of the customer stops working; its link does not.
func mintMagicLink(ctx context.Context, tx *tenancy.Tx, customerID string, minutes float64) (raw, code string, err error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", "", err
	}
	raw, code = newToken(), fmt.Sprintf("%06d", n)
	if _, err := tx.Exec(ctx, `UPDATE customer_token SET payload = payload - 'codeHash' WHERE store_id = $1 AND customer_id = $2 AND kind = 'magic_link'
		AND used_at IS NULL AND payload->>'codeHash' IS NOT NULL`, tx.StoreID(), customerID); err != nil {
		return "", "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO customer_token (store_id, customer_id, kind, token_hash, payload, expires_at)
		VALUES ($1, $2, 'magic_link', $3, jsonb_build_object('codeHash', $4::text), now() + ($5::float8 * interval '1 minute'))`,
		tx.StoreID(), customerID, hash(raw), hashCode(customerID, code), minutes)
	return raw, code, err
}

// RequestMagicLink is POST /v1/shop/auth/magic-link/request. Every request counts against the address, because each can
// send a mail.
func (s *Service) RequestMagicLink(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, addressBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	policy := s.magicPolicy(st.Config)
	if !policy.enabled {
		return errMagicOff()
	}
	return s.mailOnRequest(w, r, st, in, "magiclink:", func(ctx context.Context, tx *tenancy.Tx, customerID, email string) error {
		raw, code, err := mintMagicLink(ctx, tx, customerID, policy.minutes)
		if err != nil {
			return err
		}
		from := s.sender(st)
		return from.Send(ctx, tx, "magic_link", email, "", from.MagicLink(from.StorefrontURL+policy.path+"?token="+raw, jsval.Number(policy.minutes), code))
	})
}

// mailOnRequest is the shape of every "mail me a link" route: throttle, bot check, then mint and mail if the address has an
// account. The customer row is locked, so that a link is never minted for an address the account is just giving up.
func (s *Service) mailOnRequest(w http.ResponseWriter, r *http.Request, st *stores.Store, in *reqin.Object, bucket string,
	send func(ctx context.Context, tx *tenancy.Tx, customerID, email string) error) error {
	ctx, ip, email := r.Context(), s.ClientIP(r), auth.NormalizeEmail(in.Text("email"))
	bucket += email
	// Counted before anything is sent, so that requests at the same moment cannot all pass and flood a mailbox.
	retry, err := s.Limiter.AttemptRetryAfter(ctx, ip, bucket)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		return errBot
	}
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := customer(ctx, tx, true, "email = $2", email)
		if err != nil || c == nil {
			return err
		}
		return send(ctx, tx, c.ID, email)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

var tokenBody = reqin.Shape(reqin.Field{Name: "token", Type: reqin.String(reqin.Min(20), reqin.Max(512))})

// redeemed signs in the owner of a magic link or code that this transaction has just consumed. It proves the mailbox.
//
// Until then anyone could have registered the address and waited for its owner. What was set up before the proof ends
// here, unless the browser is signed in to the account: then the one who registered it is the one who reads its mail.
func (s *Service) redeemed(ctx context.Context, tx *tenancy.Tx, r *http.Request, st *stores.Store, c *row) (*signedIn, error) {
	if !c.EmailVerified {
		me, err := s.me(ctx, tx, r)
		if err != nil {
			return nil, err
		}
		if me == nil || me.ID != c.ID {
			if err := dispossess(ctx, tx, c.ID); err != nil {
				return nil, err
			}
		}
		if err := setVerified(ctx, tx, c.ID); err != nil {
			return nil, err
		}
	}
	if _, err := s.Loyalty.GrantSignup(ctx, tx, c.ID); err != nil {
		return nil, err
	}
	c.EmailVerified = true
	return s.signIn(ctx, tx, st, c.customerOut)
}

// dispossess ends every way into an account whose address nobody had proven: password, passkeys, sessions, and a change of
// the address that is under way. Its other links were mailed to the address itself.
func dispossess(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	if _, err := tx.Exec(ctx, "UPDATE customer SET password_hash = NULL, updated_at = $3 WHERE store_id = $1 AND id = $2", tx.StoreID(), customerID, now()); err != nil {
		return err
	}
	if err := deletePasskeys(ctx, tx, customerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = $3 WHERE store_id = $1 AND customer_id = $2 AND kind = 'email_change' AND used_at IS NULL", tx.StoreID(), customerID, now()); err != nil {
		return err
	}
	return endSessions(ctx, tx, customerID)
}

func setVerified(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, "UPDATE customer SET email_verified = true, updated_at = $3 WHERE store_id = $1 AND id = $2", tx.StoreID(), customerID, now())
	return err
}

// ConsumeMagicLink is POST /v1/shop/auth/magic-link/consume. One conditional update spends the token, so of two requests
// with one token exactly one signs in.
func (s *Service) ConsumeMagicLink(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, tokenBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if !s.magicPolicy(st.Config).enabled {
		return errMagicOff()
	}
	tokenHash := hash(in.Text("token"))
	var out *signedIn
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		out = nil
		c, err := ownerOfToken(ctx, tx, tokenHash, "magic_link")
		if err != nil || c == nil {
			return err
		}
		n, err := tx.Exec(ctx, `UPDATE customer_token SET used_at = now() WHERE token_hash = $1 AND kind = 'magic_link' AND store_id = $2 AND customer_id = $3
			AND used_at IS NULL AND expires_at > now()`, tokenHash, st.ID, c.ID)
		if err != nil || n == 0 {
			return err
		}
		out, err = s.redeemed(ctx, tx, r, st, c)
		return err
	}); err != nil {
		return err
	}
	if out == nil {
		return fail(http.StatusConflict, "MAGIC_LINK_INVALID", "token is invalid, expired, or already used")
	}
	return s.welcomeProven(w, r, st, out)
}

// ownerOfToken finds the customer of an unspent token and locks the customer row, before the token is touched. An e-mail
// change or erasure that held the lock has then already burned the token.
func ownerOfToken(ctx context.Context, tx *tenancy.Tx, tokenHash, kind string) (*row, error) {
	var id string
	err := tx.QueryRow(ctx, "SELECT customer_id::text FROM customer_token WHERE token_hash = $1 AND kind = $2 AND store_id = $3 AND used_at IS NULL LIMIT 1", tokenHash, kind, tx.StoreID()).Scan(&id)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return customer(ctx, tx, true, "id = $2", id)
}

var codeBody = reqin.Shape(reqin.Field{Name: "email", Type: address()}, reqin.Field{Name: "code", Type: reqin.String(reqin.Min(1), reqin.Max(32))})

// ConsumeMagicCode is POST /v1/shop/auth/magic-link/consume-code. Failures count per network and, over all networks, per
// address: that is what keeps six digits out of guessing range. Every failure reads the same.
func (s *Service) ConsumeMagicCode(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, codeBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if !s.magicPolicy(st.Config).enabled {
		return errMagicOff()
	}
	ctx, email := r.Context(), auth.NormalizeEmail(in.Text("email"))
	budget := s.mailboxBudget(s.ClientIP(r), "magiccode", email)
	retry, err := budget.retryAfter(ctx)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	var out *signedIn
	if code := normalizeCode(in.Text("code")); code != "" {
		if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			out = nil
			c, err := customer(ctx, tx, true, "email = $2", email)
			if err != nil || c == nil {
				return err
			}
			n, err := tx.Exec(ctx, `UPDATE customer_token SET used_at = now() WHERE store_id = $1 AND customer_id = $2 AND kind = 'magic_link' AND used_at IS NULL
				AND expires_at > now() AND payload->>'codeHash' = $3`, st.ID, c.ID, hashCode(c.ID, code))
			if err != nil {
				return err
			}
			if n == 0 {
				return missedCode(ctx, tx, c.ID)
			}
			out, err = s.redeemed(ctx, tx, r, st, c)
			return err
		}); err != nil {
			return err
		}
	}
	if out == nil {
		if err := budget.record(ctx); err != nil {
			return err
		}
		return fail(http.StatusConflict, "MAGIC_LINK_INVALID", "code is invalid, expired, or already used")
	}
	if err := budget.clear(ctx); err != nil {
		return err
	}
	return s.welcomeProven(w, r, st, out)
}

// missedCode counts a wrong guess on the code itself, under the customer's lock. The budget above is checked before the
// guess and counted after it, so guesses at the same moment pass it together; after eight the code is dead, its link not.
func missedCode(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, `UPDATE customer_token SET payload = CASE WHEN coalesce((payload->>'misses')::int, 0) >= $3 - 1 THEN payload - 'codeHash' - 'misses'
			ELSE jsonb_set(payload, '{misses}', to_jsonb(coalesce((payload->>'misses')::int, 0) + 1)) END
		WHERE store_id = $1 AND customer_id = $2 AND kind = 'magic_link' AND used_at IS NULL AND payload->>'codeHash' IS NOT NULL`, tx.StoreID(), customerID, codeTries)
	return err
}

const codeTries = 8

// mailboxBudget counts twice: per network and address, and per address alone, so that many networks together cannot flood
// or guess at one mailbox. The keys never depend on whether the address has an account.
type mailboxBudget struct {
	s    *Service
	keys [2][2]string // address of the client, identifier
}

func (s *Service) mailboxBudget(ip, name, email string) mailboxBudget {
	return mailboxBudget{s, [2][2]string{{ip, name + ":" + email}, {"*", name + "-addr:" + email}}}
}

func (b mailboxBudget) retryAfter(ctx context.Context) (longest int, err error) {
	for _, k := range b.keys {
		n, err := b.s.Limiter.LoginRetryAfter(ctx, k[0], k[1])
		if err != nil {
			return 0, err
		}
		longest = max(longest, n)
	}
	return longest, nil
}

func (b mailboxBudget) record(ctx context.Context) error {
	for _, k := range b.keys {
		if err := b.s.Limiter.RecordLoginFailure(ctx, k[0], k[1]); err != nil {
			return err
		}
	}
	return nil
}

func (b mailboxBudget) clear(ctx context.Context) error {
	for _, k := range b.keys {
		if err := b.s.Limiter.ClearLoginAttempts(ctx, k[0], k[1]); err != nil {
			return err
		}
	}
	return nil
}
