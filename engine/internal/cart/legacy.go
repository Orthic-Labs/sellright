package cart

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type unresolvedLine struct {
	VariantID string `json:"variantId"`
	Quantity  int64  `json:"quantity"`
}

type migrated struct {
	Receipt     string          `json:"receipt"`
	Cart        *Response       `json:"cart"`
	CouponCode  *string         `json:"couponCode"`
	CountryCode *string         `json:"countryCode"`
	Unresolved  json.RawMessage `json:"unresolved"`
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// payloadHash identifies the input of a claim. The keys are in the canonical order both engines hash.
func (in legacyInput) payloadHash() (string, error) {
	type item struct {
		Quantity  int64  `json:"quantity"`
		VariantID string `json:"variantId"`
	}
	var items *[]item
	if in.items != nil {
		list := make([]item, len(in.items))
		for i, l := range in.items {
			list[i] = item{l.quantity, l.variantID}
		}
		items = &list
	}
	var codes *[]string
	if in.couponCodes != nil {
		codes = &in.couponCodes
	}
	b, err := jsonx.Marshal(struct {
		CountryCode *string   `json:"countryCode"`
		CouponCode  *string   `json:"couponCode"`
		CouponCodes *[]string `json:"couponCodes,omitempty"`
		Items       *[]item   `json:"items"`
	}{in.countryCode, in.couponCode, codes, items})
	return sha(string(b)), err
}

// MigrateLegacy is POST /v1/shop/cart/legacy-migration: it takes over the cart a shopper had on the previous platform,
// or the copy their browser kept, exactly once. The claim row is the receipt; repeating a claim answers from it.
func (s *Service) MigrateLegacy(w http.ResponseWriter, r *http.Request) error {
	st, err := s.admit(r)
	if err != nil {
		return err
	}
	v, sent, err := readBody(r)
	if err != nil {
		return err
	}
	if !sent {
		return errNoBody
	}
	c := &checker{}
	in := c.legacy(v)
	if err := c.err(); err != nil {
		return answer(w, r, err)
	}
	var out *migrated
	err = s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.migrate(ctx, tx, st, in, auth.CustomerToken(r), auth.LegacyCustomerToken(r))
		return err
	})
	if err != nil {
		return answer(w, r, err)
	}
	w.Header().Set("Cache-Control", "no-store")
	if out == nil {
		return httpx.NewError(http.StatusConflict, "LEGACY_MIGRATION_CONFLICT", "Saved cart changed; preserve browser cart & retry after reconciliation")
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type legacyGrant struct {
	id                                          string
	authenticated                               bool
	customerID, cartID, couponCode, countryCode *string
}

type legacyClaim struct {
	id, payloadHash                          string
	grantID, cartID, couponCode, countryCode *string
	retired                                  bool
	unresolved                               json.RawMessage
}

func firstOf(values ...*string) *string {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

// migrate returns nil when the saved cart no longer is what the claim describes. It has then written nothing.
func (s *Service) migrate(ctx context.Context, tx *tenancy.Tx, st *Store, in legacyInput, token, legacyToken string) (*migrated, error) {
	claimHash := sha(in.claimID)
	payloadHash, err := in.payloadHash()
	if err != nil {
		return nil, err
	}
	localCodes := in.couponCodes
	if localCodes == nil {
		localCodes = []string{}
		if in.couponCode != nil && *in.couponCode != "" {
			localCodes = []string{*in.couponCode}
		}
	}
	// Serialises the first claim with its retries; the cart's row lock below serialises it with every other change.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "legacy-cart:"+st.ID+":"+claimHash); err != nil {
		return nil, err
	}
	receipt, err := claimBy(ctx, tx, claimHash)
	if err != nil {
		return nil, err
	}
	if receipt != nil && receipt.payloadHash != payloadHash {
		return nil, nil
	}
	source := token
	if source == "" {
		source = legacyToken
	}
	var grant *legacyGrant
	if source != "" {
		if grant, err = lockGrant(ctx, tx, sha(source), s.nowMS()); err != nil {
			return nil, err
		}
	}
	// A signed-in session must still be alive here: signing out must not be undone by a migration.
	if grant != nil && grant.authenticated {
		if token == "" {
			return nil, nil
		}
		c, _, err := s.auth.ResolveLegacySession(ctx, tx, token)
		if err != nil || c == nil {
			return nil, err
		}
	}
	if receipt != nil && receipt.grantID != nil && (grant == nil || grant.id != *receipt.grantID) {
		return nil, nil
	}
	if receipt == nil && grant != nil && in.items != nil {
		if claimed, err := claimExists(ctx, tx, "grant_id = $1 AND source_only = false", grant.id); err != nil || claimed {
			return nil, err
		}
	}
	var cartID *string
	if receipt != nil {
		cartID = receipt.cartID
	} else if grant != nil {
		cartID = grant.cartID
	}
	var row *Row
	if cartID != nil {
		if row, err = readRow(ctx, tx, "SELECT "+rowColumns+" FROM cart WHERE store_id = $1 AND id = $2 FOR UPDATE", tx.StoreID(), *cartID); err != nil {
			return nil, err
		}
	}
	if localCodes, err = money.CanonicalCouponCodes(localCodes); err != nil {
		return nil, err
	}
	out := &migrated{Receipt: in.claimID, CountryCode: in.countryCode, Unresolved: json.RawMessage("[]")}
	if receipt != nil {
		out.CountryCode = firstOf(receipt.countryCode, out.CountryCode)
		out.CouponCode = receipt.couponCode
	}
	if grant != nil {
		out.CountryCode = firstOf(out.CountryCode, grant.countryCode)
	}
	if receipt == nil {
		if in.items == nil {
			if grant != nil {
				out.CouponCode = grant.couponCode
			}
		} else if len(localCodes) > 0 {
			out.CouponCode = &localCodes[0]
		}
	}
	options := ResponseOptions{Token: token}
	if out.CountryCode != nil {
		options.ShipCountry = *out.CountryCode
	}
	usable := row != nil && live(row) && row.ExpiresAt != nil && row.ExpiresAt.UnixMilli() > s.nowMS().UnixMilli()

	if receipt != nil { // every replay looks at the cart again; a finished one stays retired
		out.Unresolved = receipt.unresolved
		if receipt.retired || !usable {
			out.CouponCode = nil
			if !receipt.retired {
				_, err = tx.Exec(ctx, "UPDATE legacy_cart_claim SET retired_at = $2, cart_id = NULL WHERE id = $1", receipt.id, s.nowMS())
			}
			return out, err
		}
		out.Cart, err = s.CartResponse(ctx, tx, st, row, options)
		return out, err
	}
	claim := legacyClaim{payloadHash: payloadHash, couponCode: out.CouponCode, countryCode: out.CountryCode, unresolved: out.Unresolved}
	if grant != nil {
		claim.grantID = &grant.id
	}
	if in.items == nil {
		if grant != nil { // another tab cannot adopt the same cart a second time
			if consumed, err := claimExists(ctx, tx, "grant_id = $1 AND source_only = true", grant.id); err != nil || consumed {
				out.CouponCode = nil
				return out, err
			}
		}
		if usable {
			claim.cartID = &row.ID
		}
		if err := s.insertClaim(ctx, tx, claimHash, claim, true, !usable); err != nil || !usable {
			return out, err
		}
		out.Cart, err = s.CartResponse(ctx, tx, st, row, options)
		return out, err
	}
	quantities := map[string]int64{}
	var order []string
	for _, l := range in.items {
		if _, seen := quantities[l.variantID]; !seen {
			order = append(order, l.variantID)
		}
		if quantities[l.variantID] += l.quantity; quantities[l.variantID] > 9999 {
			return nil, nil
		}
	}
	if row != nil {
		if !usable || row.Revision != 0 {
			return nil, nil
		}
		if claimed, err := claimExists(ctx, tx, "cart_id = $1 AND source_only = false", row.ID); err != nil || claimed {
			return nil, err
		}
	} else {
		if grant != nil && grant.customerID != nil {
			row, err = s.insertFor(ctx, tx, st, grant.customerID, []string{}, nil)
		} else {
			row, err = s.insert(ctx, tx, st, token, []string{}, nil)
		}
		if err != nil {
			return nil, err
		}
	}
	lines, unresolved := []Item{}, []unresolvedLine{}
	for _, id := range order {
		skus, err := legacySKUs(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		sku := "vendure-unresolved:" + id
		if len(skus) == 1 {
			sku = skus[0]
		} else {
			unresolved = append(unresolved, unresolvedLine{id, quantities[id]})
		}
		lines = append(lines, Item{sku, quantities[id]})
	}
	// The browser's copy and the saved cart are the same cart: replace the lines, never add to them.
	if _, err := tx.Exec(ctx, "DELETE FROM cart_line WHERE store_id = $1 AND cart_id = $2", tx.StoreID(), row.ID); err != nil {
		return nil, err
	}
	if _, err := s.applyLines(ctx, tx, st, row, lines, setLines); err != nil {
		return nil, err
	}
	if row, err = setCoupons(ctx, tx, row.ID, localCodes); err != nil {
		return nil, err
	}
	if out.Unresolved, err = jsonx.Marshal(unresolved); err != nil {
		return nil, err
	}
	claim.cartID, claim.unresolved = &row.ID, out.Unresolved
	if err := s.insertClaim(ctx, tx, claimHash, claim, false, false); err != nil {
		return nil, err
	}
	out.Cart, err = s.CartResponse(ctx, tx, st, row, options)
	return out, err
}

func claimBy(ctx context.Context, tx *tenancy.Tx, hash string) (*legacyClaim, error) {
	var c legacyClaim
	err := tx.QueryRow(ctx, `SELECT id::text, payload_hash, grant_id::text, cart_id::text, coupon_code, country_code, retired_at IS NOT NULL, unresolved
		FROM legacy_cart_claim WHERE store_id = $1 AND claim_hash = $2`, tx.StoreID(), hash).
		Scan(&c.id, &c.payloadHash, &c.grantID, &c.cartID, &c.couponCode, &c.countryCode, &c.retired, &c.unresolved)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func lockGrant(ctx context.Context, tx *tenancy.Tx, tokenHash string, now time.Time) (*legacyGrant, error) {
	var g legacyGrant
	err := tx.QueryRow(ctx, `SELECT id::text, authenticated, customer_id::text, cart_id::text, coupon_code, country_code FROM legacy_session_grant
		WHERE store_id = $1 AND token_hash = $2 AND expires_at > $3 FOR UPDATE`, tx.StoreID(), tokenHash, now).
		Scan(&g.id, &g.authenticated, &g.customerID, &g.cartID, &g.couponCode, &g.countryCode)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func claimExists(ctx context.Context, tx *tenancy.Tx, where, id string) (found bool, err error) {
	err = tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM legacy_cart_claim WHERE "+where+")", id).Scan(&found)
	return found, err
}

func (s *Service) insertClaim(ctx context.Context, tx *tenancy.Tx, hash string, c legacyClaim, sourceOnly, retired bool) error {
	var retiredAt *time.Time
	if retired {
		now := s.nowMS()
		retiredAt = &now
	}
	_, err := tx.Exec(ctx, `INSERT INTO legacy_cart_claim (id, store_id, claim_hash, payload_hash, grant_id, source_only, cart_id, retired_at, coupon_code, country_code, unresolved)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::text::jsonb)`, newUUID(), tx.StoreID(), hash, c.payloadHash, c.grantID, sourceOnly, c.cartID, retiredAt,
		c.couponCode, c.countryCode, string(c.unresolved))
	return err
}

func legacySKUs(ctx context.Context, tx *tenancy.Tx, variantID string) ([]string, error) {
	rows, err := tx.Query(ctx, "SELECT sku FROM product_variant WHERE store_id = $1 AND metafields->>'vendureId' = $2", tx.StoreID(), variantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sku string
		if err := rows.Scan(&sku); err != nil {
			return nil, err
		}
		out = append(out, sku)
	}
	return out, rows.Err()
}
