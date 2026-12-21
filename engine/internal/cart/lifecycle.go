// Package cart is the persisted shopping cart and its price. The server prices every cart from live rows; a client never
// supplies a price. Checkout uses the same Service.PriceCart and Service.CartResponse.
package cart

import (
	"encoding/json"
	"errors"
	"math"
	"time"
)

// Lifecycle says how long carts live. RetentionDays nil keeps an abandoned cart for good.
type Lifecycle struct {
	AbandonAfterHours float64  // inactivity after which a cart with lines counts as abandoned
	TTLDays           float64  // written to expires_at on every change; only empty active carts are deleted by it
	RetentionDays     *float64 // how long an abandoned cart can still be resumed
}

// ForStore applies store.config.cart over the deployment's defaults. Only positive numbers count: a retention of 0 would
// mean "delete at once", which must not happen by accident.
func (d Lifecycle) ForStore(config json.RawMessage) Lifecycle {
	var top, cart map[string]json.RawMessage
	if json.Unmarshal(config, &top) == nil {
		_ = json.Unmarshal(top["cart"], &cart)
	}
	positive := func(key string) *float64 {
		var v *float64
		if json.Unmarshal(cart[key], &v) != nil || v == nil || *v <= 0 {
			return nil
		}
		return v
	}
	if v := positive("abandonAfterHours"); v != nil {
		d.AbandonAfterHours = *v
	}
	if v := positive("ttlDays"); v != nil {
		d.TTLDays = *v
	}
	if v := positive("retentionDays"); v != nil {
		d.RetentionDays = v
	}
	return d
}

const dayMS = 24 * 60 * 60 * 1000

// Expiry is when a cart changed at now expires.
func Expiry(now time.Time, ttlDays float64) (time.Time, error) {
	ms := math.Trunc(float64(now.UnixMilli()) + float64(ttlDays*dayMS))
	if math.IsNaN(ms) || math.Abs(ms) > 8.64e15 { // the range of a JavaScript Date
		return time.Time{}, errors.New("cart expiry is out of range")
	}
	return time.UnixMilli(int64(ms)).UTC(), nil
}

// Abandonable is true for a cart with lines that nobody changed for windowHours.
func Abandonable(updatedAt time.Time, lines int, now time.Time, windowHours float64) bool {
	return lines > 0 && float64(now.UnixMilli()-updatedAt.UnixMilli()) >= float64(windowHours*60*60*1000)
}
