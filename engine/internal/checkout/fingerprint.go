package checkout

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/checkout/jsvalue"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
)

// The fingerprint of a checkout request is stored with its order (metadata.checkoutFingerprint), so that a retry with
// the same Idempotency-Key is told apart from another order under a reused key. Both engines read each other's stored
// values: one different byte in the text below refuses a shopper's retry.

type fingerprintItem struct {
	SKU      string `json:"sku"`
	Quantity int64  `json:"quantity"`
}

// basis is the hashed text's fields in their order. A field added later is left out when it was not sent, because
// orders stored before it have to replay.
type basis struct {
	V                  int                `json:"v"`
	CartToken          *string            `json:"cartToken"`
	Items              *[]fingerprintItem `json:"items"`
	CouponCode         *string            `json:"couponCode"`
	CouponCodes        *[]string          `json:"couponCodes,omitempty"`
	AcceptedQuoteHash  *string            `json:"acceptedQuoteHash,omitempty"`
	GiftCardCode       *string            `json:"giftCardCode"`
	RedeemPoints       int64              `json:"redeemPoints,omitempty"`
	ShippingMethodCode *string            `json:"shippingMethodCode"`
	Email              *string            `json:"email"`
	ShippingAddress    *address           `json:"shippingAddress"`
	BillingAddress     *address           `json:"billingAddress"`
	LegalAcceptance    json.RawMessage    `json:"legalAcceptance"`
}

// fingerprint returns the normalized request a policy may hash its own way, and the hash. The items count only without
// a server cart: with one, they come from the cart and the client's list may be stale.
func fingerprint(q *request, ext policy.Extensions) (request json.RawMessage, hash string, err error) {
	compare := jsvalue.Comparer()
	b := basis{V: 1, CartToken: q.cartToken, CouponCode: q.couponCode, AcceptedQuoteHash: q.acceptedQuoteHash, GiftCardCode: q.giftCardCode, RedeemPoints: q.redeemPoints,
		ShippingMethodCode: q.methodSent, ShippingAddress: q.shipTo, BillingAddress: q.billTo}
	if q.cartRef() == "" {
		items := []fingerprintItem{}
		for _, i := range slices.SortedStableFunc(slices.Values(q.items), func(a, b cart.Item) int {
			if c := compare(a.SKU, b.SKU); c != 0 {
				return c
			}
			return int(max(-1, min(1, a.Quantity-b.Quantity)))
		}) {
			items = append(items, fingerprintItem(i))
		}
		b.Items = &items
	}
	if q.couponCodes != nil {
		b.CouponCodes = &q.couponCodes
	}
	if q.email != nil {
		email := q.contact()
		b.Email = &email
	}
	if b.LegalAcceptance, err = jsvalue.Stringify(jsvalue.Stable(q.legalAcceptance, compare)); err != nil {
		return nil, "", err
	}
	if request, err = jsonx.Marshal(b); err != nil {
		return nil, "", err
	}
	hashed := slices.Clone(request)
	if len(ext) > 0 {
		blocks := jsvalue.NewObject()
		for _, x := range ext {
			v, err := jsvalue.Parse(x.Value)
			if err != nil {
				return nil, "", err
			}
			blocks.Set(x.PolicyID, v)
		}
		blocks.Order()
		text, err := jsvalue.Stringify(jsvalue.Stable(blocks, compare))
		if err != nil {
			return nil, "", err
		}
		hashed = slices.Concat(hashed[:len(hashed)-1], []byte(`,"extensions":`), text, []byte("}"))
	}
	sum := sha256.Sum256(hashed)
	return request, hex.EncodeToString(sum[:]), nil
}

// matches reports whether an order may answer a request with this fingerprint. An order from before fingerprints has
// none and still replays. A policy's legacy candidate counts only when it equals the order's own stored value.
func matches(metadata json.RawMessage, fingerprint string, legacy ...string) bool {
	var m map[string]json.RawMessage
	var stored *string
	if json.Unmarshal(metadata, &m) != nil || json.Unmarshal(m["checkoutFingerprint"], &stored) != nil || stored == nil {
		return true
	}
	return *stored == fingerprint || slices.Contains(legacy, *stored)
}
