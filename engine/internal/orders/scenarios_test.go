package orders_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/checkout/checkouttest"
	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) checkouttest.Owner {
	c := testdb.Owner(t)
	return checkouttest.Owner{
		Exec: func(sql string) error { _, err := c.Exec(t.Context(), sql); return err },
		Texts: func(sql string, args ...any) (out []string, err error) {
			rows, err := c.Query(t.Context(), sql, args...)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					return nil, err
				}
				out = append(out, s)
			}
			return out, rows.Err()
		},
	}
}

type sqlFacts struct {
	Payment     string `json:"payment"`
	Balance     string `json:"balance"`
	Due         string `json:"due"`
	Fulfillment string `json:"fulfillment"`
}

type listed struct {
	ID string `json:"id"`
	orders.StatusFacts
	Lines        []orders.Line        `json:"lines"`
	Fulfillments []orders.Fulfillment `json:"fulfillments"`
	Summary      orders.Summary       `json:"summary"`
	SQL          sqlFacts             `json:"sql"`
}

// every returns what the list pages would show of all orders of a store, and holds the SQL statuses against Go's.
func every(t *testing.T, db *tenancy.DB, store string) (any, error) {
	out := []listed{}
	err := db.WithStore(t.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, `SELECT "order".id::text, "order".state::text, "order".status, `+orders.PaymentStatusSQL()+", "+orders.PaymentStatusWithBalanceSQL()+", "+orders.PaymentStatusWithBalanceColumnSQL()+", "+orders.BalanceDueSQL()+"::text, "+
			orders.FulfillmentStatusSQL()+` FROM "order" WHERE "order".store_id = $1 ORDER BY "order".id`, store)
		if err != nil {
			return err
		}
		defer rows.Close()
		var refs []orders.Ref
		var ids []string
		for rows.Next() {
			var r orders.Ref
			var state, column string
			var q sqlFacts
			if err := rows.Scan(&r.ID, &state, &r.Status, &q.Payment, &q.Balance, &column, &q.Due, &q.Fulfillment); err != nil {
				return err
			}
			if column != q.Balance {
				t.Errorf("order %s: the column says %s, the filter %s", r.ID, column, q.Balance)
			}
			r.State = orderstate.State(state)
			refs, ids, out = append(refs, r), append(ids, r.ID), append(out, listed{ID: r.ID, SQL: q})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		facts, err := orders.StatusesOf(ctx, tx, refs...)
		if err != nil {
			return err
		}
		lines, err := orders.Lines(ctx, tx, ids...)
		if err != nil {
			return err
		}
		shipments, err := orders.Fulfillments(ctx, tx, ids...)
		if err != nil {
			return err
		}
		for i := range out {
			o := &out[i]
			o.StatusFacts, o.Lines, o.Fulfillments = facts[o.ID], append([]orders.Line{}, lines[o.ID]...), append([]orders.Fulfillment{}, shipments[o.ID]...)
			slices.SortFunc(o.Lines, func(a, b orders.Line) int { return strings.Compare(a.SKU, b.SKU) })
			o.Summary = orders.Summarize(o.Lines, o.Fulfillments)
			if o.SQL.Balance != string(o.PaymentStatus) || o.SQL.Fulfillment != string(o.FulfillmentStatus) {
				t.Errorf("order %s: SQL says %+v, Go %+v", o.ID, o.SQL, o.StatusFacts)
			}
		}
		return nil
	})
	return out, err
}

// stripe is the stand-in orders.vec.ts uses: order metadata says what Stripe knew.
func stripe(ctx context.Context, db *tenancy.DB, storeID, orderID string) error {
	return db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE "order" SET state = 'Paid' WHERE id = $1 AND metadata ? 'stubPaid'`, orderID); err != nil {
			return err
		}
		var fail bool
		err := tx.QueryRow(ctx, `SELECT coalesce(metadata ? 'stubFail', false) FROM "order" WHERE id = $1`, orderID).Scan(&fail)
		if err == nil && fail {
			err = errors.New("stripe is down")
		}
		return err
	})
}

// The TypeScript app answered every request first (testdata/README.md). ENGINE_ORDERS_CORPUS names a larger file.
func TestMatchesTypeScript(t *testing.T) {
	testdb.Reset(t) // the stores' ids are fixed
	db := testdb.Open(t, "4")
	app, err := checkouttest.New(db)
	if err != nil {
		t.Fatal(err)
	}
	app.Stripe = func(ctx context.Context, storeID, orderID string) error { return stripe(ctx, db, storeID, orderID) }
	checkouttest.Replay(t, "testdata/scenarios.jsonl.gz", "ENGINE_ORDERS_CORPUS", app, owner(t), []string{"GET orders/* 200", "GET orders/* 404 ORDER_NOT_FOUND", "GET orders/* 400 ZodError",
		"GET orders/*/state 200", "GET orders/*/state 404 ORDER_NOT_FOUND", "GET orders/*/state 400 ZodError", "facts"}, func(store string) (any, error) { return every(t, db, store) })
}

func TestStatusesAreClosed(t *testing.T) {
	if _, err := orders.DeriveStatus("New", false); err == nil {
		t.Error("an unknown order state has a status")
	}
	if _, err := orders.DerivePaymentStatus("New", nil, nil); err == nil {
		t.Error("an unknown order state has a payment status")
	}
	for state, want := range map[orderstate.State]orders.Status{orderstate.PendingPayment: orders.Open, orderstate.Cancelled: orders.Cancelled, orderstate.Paid: orders.Completed,
		orderstate.PartiallyRefunded: orders.Completed, orderstate.Refunded: orders.Completed} {
		if got, err := orders.DeriveStatus(state, false); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", state, got, err, want)
		}
		if got, err := orders.DeriveStatus(state, true); err != nil || got != orders.Archived {
			t.Errorf("deleted %s: %s %v", state, got, err)
		}
	}
}
