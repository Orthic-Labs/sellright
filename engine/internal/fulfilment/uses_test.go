package fulfilment

import (
	"context"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// Deleting a cancelled order must not make its discount count as used again.
func TestADeletedOrderKeepsItsDiscountUseGivenBack(t *testing.T) {
	db, c := testdb.Open(t, "4"), testdb.Owner(t)
	store := testdb.Store(t, c, "purge-uses", "{}")
	var promotion, order string
	if err := c.QueryRow(t.Context(), "INSERT INTO promotion (store_id, code, type, value, used_count) VALUES ($1, 'ONCE', 'percentage', 10, 1) RETURNING id::text", store).Scan(&promotion); err != nil {
		t.Fatal(err)
	}
	if err := c.QueryRow(t.Context(), `INSERT INTO "order" (store_id, code, state, grand_total, subtotal) VALUES ($1, 'U-1', 'Cancelled', 100, 100) RETURNING id::text`, store).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(t.Context(), "INSERT INTO promotion_usage (store_id, promotion_id, order_id) VALUES ($1, $2, $3)", store, promotion, order); err != nil {
		t.Fatal(err)
	}
	if err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
		return returnUses(ctx, tx, order)
	}); err != nil {
		t.Fatal(err)
	}
	var used int
	if err := c.QueryRow(t.Context(), "SELECT used_count FROM promotion WHERE id = $1", promotion).Scan(&used); err != nil || used != 0 {
		t.Errorf("used %d times (%v), want 0", used, err)
	}
}

// Staff may type a number the way it is printed, and the warehouse sends it without spaces.
func TestATrackingNumberIsTheSameWithSpaces(t *testing.T) {
	typed := "9400 1000 0000 0000 0000 00"
	v, _, _ := judge("9400100000000000000000", orderstate.Paid, false, []Item{{}}, []past{{state: shipped, tracking: &typed}})
	if v != alreadyShipped {
		t.Errorf("judged %s, want %s", v, alreadyShipped)
	}
}
