package stock

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Item struct {
	SKU      string
	Quantity int64
}

type Variant struct {
	ID              string
	SKU             string
	Enabled         bool
	IsPreOrder      bool
	FulfillmentType *string // nil means physical; an empty string does not
}

// UnavailableError names the SKUs that could not be fully reserved. Returning it must roll the transaction back:
// allocations for the other items are already written.
type UnavailableError struct{ SKUs []string }

func (e *UnavailableError) Error() string {
	return "unavailable or out of stock: " + strings.Join(e.SKUs, ", ")
}

// Reservable is true when a variant takes part in stock allocation: enabled, not a pre-order, and physical.
func (v *Variant) Reservable() bool {
	return v != nil && v.Enabled && !v.IsPreOrder && (v.FulfillmentType == nil || *v.FulfillmentType == "physical")
}

// Unknown returns the SKUs of items whose variant is missing or disabled.
func Unknown(items []Item, bySKU map[string]*Variant) []string {
	var out []string
	for _, i := range items {
		if v := bySKU[i.SKU]; v == nil || !v.Enabled {
			out = append(out, i.SKU)
		}
	}
	return out
}

// Reservation is the outcome of Reserve.
type Reservation struct {
	// Changed is true when a stock row was updated. The caller must then announce the stock change after its own
	// transaction commits (tx.AfterCommit), never before: a rolled-back reservation never happened.
	Changed bool
	// Backorder holds, per input item, whether it needed more units than ship now. Decided by the statement that
	// allocated the stock, under its row lock.
	Backorder []bool
}

// Reserve allocates stock for every physical, non-pre-order item, or returns *UnavailableError.
//
// The condition is on_hand + incoming - allocated >= quantity, checked and applied by one UPDATE, so parallel checkouts
// cannot oversell. Rows are updated in ascending variant id, the order of locks.StockRowsInOrder, so they cannot
// deadlock either.
func Reserve(ctx context.Context, tx *tenancy.Tx, items []Item, bySKU map[string]*Variant) (Reservation, error) {
	res := Reservation{Backorder: make([]bool, len(items))}
	type line struct {
		key   string
		index int
	}
	var physical []line
	for i, item := range items {
		if v := bySKU[item.SKU]; v.Reservable() {
			physical = append(physical, line{strings.ToLower(v.ID), i})
		}
	}
	slices.SortStableFunc(physical, func(a, b line) int { return cmp.Compare(a.key, b.key) })
	var failed []int
	for _, l := range physical {
		res.Changed = true
		// RETURNING sees the row after the update, so the allocation before it is allocated - quantity.
		err := tx.QueryRow(ctx, `UPDATE "stock" SET allocated = allocated + $1::int
			WHERE variant_id = $2 AND store_id = $3 AND (on_hand + incoming - allocated) >= $1::int
			RETURNING ($1::int > greatest(on_hand - (allocated - $1::int), 0)) AS backorder`,
			items[l.index].Quantity, l.key, tx.StoreID()).Scan(&res.Backorder[l.index])
		if tenancy.NoRows(err) {
			failed = append(failed, l.index)
		} else if err != nil {
			return Reservation{}, err
		}
	}
	if len(failed) > 0 {
		slices.Sort(failed) // reported in the caller's order
		skus := make([]string, len(failed))
		for i, index := range failed {
			skus[i] = items[index].SKU
		}
		return Reservation{}, &UnavailableError{skus}
	}
	return res, nil
}

// InsufficientOnHandError refuses a shipment of units that have not arrived. The route answers 409 INSUFFICIENT_ON_HAND
// with skus, onHand and requested beside the error.
type InsufficientOnHandError struct {
	SKU               string
	OnHand, Requested int64
}

const InsufficientOnHandCode = "INSUFFICIENT_ON_HAND"

func (e *InsufficientOnHandError) Error() string {
	return fmt.Sprintf("cannot ship %d x %s: only %d on hand (the rest is still incoming; receive it first)", e.Requested, e.SKU, e.OnHand)
}

// ShipmentLine is one variant leaving the warehouse.
type ShipmentLine struct {
	VariantID, SKU string
	Quantity       int64
}

// ConsumeForShipment takes shipped units off on_hand and allocated. allocated may exceed on_hand (backordered units), so
// shipping more than on_hand holds is refused while units are incoming; clamping would ship stock that never arrived.
//
// carrierShipped means a carrier tracking number proves the units left: missing ones then come off incoming. Nothing is
// ever added to stock here.
func ConsumeForShipment(ctx context.Context, tx *tenancy.Tx, line ShipmentLine, carrierShipped bool) error {
	q := line.Quantity
	if q <= 0 {
		return nil
	}
	n, err := tx.Exec(ctx, `UPDATE "stock" SET on_hand = on_hand - $1::int, allocated = greatest(allocated - $1::int, 0)
		WHERE variant_id = $2 AND store_id = $3 AND on_hand >= $1::int`, q, line.VariantID, tx.StoreID())
	if err != nil || n == 1 {
		return err
	}
	if carrierShipped {
		n, err = tx.Exec(ctx, `UPDATE "stock" SET incoming = incoming - ($1::int - on_hand), on_hand = 0,
			allocated = greatest(allocated - $1::int, 0)
			WHERE variant_id = $2 AND store_id = $3 AND on_hand >= 0 AND on_hand < $1::int AND on_hand + incoming >= $1::int`,
			q, line.VariantID, tx.StoreID())
		if err != nil || n == 1 {
			return err
		}
	}
	var onHand, incoming int64
	var preOrder bool
	var fulfillment string
	err = tx.QueryRow(ctx, `SELECT stk.on_hand, stk.incoming, pv.is_pre_order, pv.fulfillment_type
		FROM "stock" stk JOIN product_variant pv ON pv.id = stk.variant_id
		WHERE stk.variant_id = $1 AND stk.store_id = $2`, line.VariantID, tx.StoreID()).Scan(&onHand, &incoming, &preOrder, &fulfillment)
	if tenancy.NoRows(err) {
		return nil // no stock row: nothing to consume
	}
	if err != nil {
		return err
	}
	if fulfillment == "physical" && !preOrder && incoming > 0 {
		return &InsufficientOnHandError{SKU: line.SKU, OnHand: onHand, Requested: q}
	}
	// Pre-order and non-physical variants, and count drift with nothing incoming: refusing would block real shipments.
	_, err = tx.Exec(ctx, `UPDATE "stock" SET on_hand = greatest(on_hand - $1::int, 0), allocated = greatest(allocated - $1::int, 0)
		WHERE variant_id = $2 AND store_id = $3`, q, line.VariantID, tx.StoreID())
	return err
}
