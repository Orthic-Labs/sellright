// Package stock holds the availability maths and every checkout-time change to stock rows. Nothing here caches: the
// numbers must be read live by the caller, in the same request.
package stock

import (
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Quantities is one stock row as read. A variant without a row is the zero value, which sells nothing.
type Quantities struct{ OnHand, Incoming, Allocated int64 }

// SellableRaw goes negative when an admin lowers stock below what is already allocated.
func (q Quantities) SellableRaw() int64 { return q.OnHand + q.Incoming - q.Allocated }

// Sellable is what can still be reserved.
func (q Quantities) Sellable() int64 { return max(0, q.SellableRaw()) }

// ShipsNow is warehouse stock not yet allocated.
func (q Quantities) ShipsNow() int64 { return max(0, q.OnHand-q.Allocated) }

// Backorder is true when nothing ships now but incoming units are still on offer.
func (q Quantities) Backorder() bool { return q.ShipsNow() == 0 && q.Sellable() > 0 }

// LineNeedsBackorder is true when a line needs at least one incoming unit.
func (q Quantities) LineNeedsBackorder(quantity int64) bool { return quantity > q.ShipsNow() }

// MinIncoming is the backorder quantity already sold; incoming may not be lowered below it.
func (q Quantities) MinIncoming() int64 { return max(0, q.Allocated-q.OnHand) }

// OversoldWarning describes a stock write that leaves more backorder sold than is incoming, or "".
func (q Quantities) OversoldWarning() string {
	if sold := q.MinIncoming(); q.Incoming > 0 && sold > q.Incoming {
		return fmt.Sprintf("%d units are sold on backorder but only %d are incoming; the difference is oversold", sold, q.Incoming)
	}
	return ""
}

// NormalizeBackorderLabel trims a label; blank means none.
func NormalizeBackorderLabel(label string) string { return jsnum.Trim(label) }

// SellableSQL and ShipsNowSQL are the same maths over a stock table alias. The alias is code, never input.
func SellableSQL(alias string) string {
	return fmt.Sprintf("(coalesce(%[1]s.on_hand, 0) + coalesce(%[1]s.incoming, 0) - coalesce(%[1]s.allocated, 0))", alias)
}

func ShipsNowSQL(alias string) string {
	return fmt.Sprintf("greatest(coalesce(%[1]s.on_hand, 0) - coalesce(%[1]s.allocated, 0), 0)", alias)
}
