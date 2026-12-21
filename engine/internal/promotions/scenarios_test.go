package promotions_test

import (
	"context"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cart/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	t.Helper()
	c := testdb.Owner(t)
	return replay.Owner{
		Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err },
		One: func(sql string) (s string, err error) {
			err = c.QueryRow(context.Background(), sql).Scan(&s)
			return s, err
		},
	}
}

// The scenarios are random stores priced by the TypeScript resolver (testdata/README.md): results, errors, the promotion
// rows left locked and all rows must match. ENGINE_PROMOTIONS_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Run(t, owner(t), db, "scenarios.jsonl.gz", "ENGINE_PROMOTIONS_CORPUS", []string{"resolve", "resolve!"}, func(ctx context.Context, tx *tenancy.Tx, o *replay.Op) (any, error) {
		var c struct {
			Now                time.Time
			Products, Verified []string
			Input              struct {
				money.StackInput
				OrderID, CustomerID, CustomerEmail, Mode string
				SelectedCreditOnly                       bool
			}
		}
		if err := o.Decode(&c); err != nil {
			return nil, err
		}
		facts, err := promotions.LoadMatchFacts(ctx, tx, c.Products)
		if err != nil {
			return nil, err
		}
		lines := []promotions.Line{}
		for i := range c.Products {
			lines = append(lines, promotions.Line{Quantity: int64(i + 1), ProductID: &c.Products[i]})
		}
		in := promotions.Input{Stack: c.Input.StackInput, OrderID: c.Input.OrderID, CustomerID: c.Input.CustomerID, CustomerEmail: c.Input.CustomerEmail, Now: c.Now, SelectedCreditOnly: c.Input.SelectedCreditOnly}
		in.Stack.CouponContext = money.StackCouponContext{ActiveVerifications: c.Verified, Items: promotions.CouponItems(append(lines, promotions.Line{Quantity: 9}), facts)}
		if c.Input.Mode == "payment" {
			in.Mode = promotions.ModePayment
		}
		return promotions.Resolve(ctx, tx, in)
	})
}
