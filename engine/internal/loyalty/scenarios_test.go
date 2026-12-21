package loyalty_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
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

// mail stands in for the e-mail outbox, as the generator does.
func mail(ctx context.Context, tx *tenancy.Tx, m loyalty.PointsMail) error {
	b, err := jsonx.Marshal(map[string]any{"name": m.Store.Name, "currency": m.Store.Currency, "points": m.Points, "balance": m.Balance, "lines": m.Lines, "dedupeKey": m.DedupeKey})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, 'mail', 'mail', $2, 'points', $3::text::jsonb)", tx.StoreID(), m.To, string(b))
	return err
}

func orNil(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// The scenarios are random ledger histories of the TypeScript functions (testdata/README.md): results, errors, the order
// rows left locked and all rows must match. ENGINE_LOYALTY_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	db := testdb.Open(t, "4")
	s := loyalty.New(locks.New(db), mail)
	want := []string{"balance", "expiry", "locked", "spend", "earn", "refund", "cancel", "editEarn", "sync", "deferred", "deferredAll", "adjust", "adjust!", "page", "review", "signup", "firstOrder", "rewards", "birthday", "reverseBonus", "reverseBonus!", "snapshot"}
	replay.Run(t, owner(t), db, "scenarios.jsonl.gz", "ENGINE_LOYALTY_CORPUS", want, func(ctx context.Context, tx *tenancy.Tx, o *replay.Op) (any, error) {
		var c struct {
			SQL, CustomerID, OrderID, RefundID, EditID, ReviewID, LedgerID, After string
			Key                                                                   string
			Now                                                                   time.Time
			Points, Refunded, Captured, Target                                    int64
			Limit                                                                 int
			ExpiryDays                                                            *int64
			Settled                                                               bool
			Viewer                                                                *auth.Customer
			Merchandise                                                           loyalty.EditedMerchandise
		}
		if err := o.Decode(&c); err != nil {
			return nil, err
		}
		const actor = "tester"
		switch o.Op {
		case "sql":
			_, err := tx.Exec(ctx, c.SQL)
			return nil, err
		case "balance":
			return loyalty.Balance(ctx, tx, c.CustomerID, c.Now)
		case "expiry":
			if err := loyalty.Lock(ctx, tx, c.CustomerID); err != nil {
				return nil, err
			}
			return s.PostExpiry(ctx, tx, c.CustomerID, c.Now)
		case "locked":
			return s.LockedAvailable(ctx, tx, c.CustomerID, c.Now)
		case "spend":
			free, err := s.LockedAvailable(ctx, tx, c.CustomerID, time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
			if err != nil || free < c.Points {
				return free, err
			}
			return -c.Points, s.ReserveRedemption(ctx, tx, c.CustomerID, c.OrderID, c.Points, c.Points*10)
		case "earn":
			return s.PostEarnForPaidOrder(ctx, tx, c.OrderID, c.Now)
		case "refund":
			return s.ReconcileRefund(ctx, tx, c.OrderID, c.RefundID, c.Refunded, c.Captured, actor)
		case "cancel":
			var settings *money.LoyaltySettings
			if c.ExpiryDays != nil {
				settings = &money.LoyaltySettings{ExpiryDays: c.ExpiryDays}
			}
			return s.ReleaseOrder(ctx, tx, c.OrderID, actor, settings)
		case "editEarn":
			return s.PostEditEarn(ctx, tx, c.OrderID, c.EditID, c.Target, actor)
		case "sync":
			return s.SyncEditEarn(ctx, tx, c.OrderID, c.EditID, c.Target, actor, c.Settled)
		case "deferred":
			return s.SettleDeferredEarn(ctx, tx, c.OrderID)
		case "deferredAll":
			return nil, s.SettleDeferredEarns(ctx, tx, c.CustomerID)
		case "adjust":
			id, p, err := s.Adjust(ctx, tx, loyalty.Adjustment{CustomerID: c.CustomerID, Points: c.Points, Reason: "why", Actor: actor, IdempotencyKey: c.Key, ExpiryDays: c.ExpiryDays})
			return map[string]any{"id": orNil(id), "balance": p}, err
		case "page":
			rows, err := loyalty.Page(ctx, tx, c.CustomerID, c.Limit, c.Viewer)
			if err != nil {
				return nil, err
			}
			b, err := json.Marshal(rows)
			if err != nil {
				return nil, err
			}
			var out []map[string]any
			err = json.Unmarshal(b, &out)
			for _, r := range out {
				if r["createdAt"] = nil; r["expiresAt"] != nil {
					r["expiresAt"] = 1
				}
			}
			if out == nil {
				out = []map[string]any{}
			}
			return out, err
		case "review":
			points, id, err := s.GrantReview(ctx, tx, c.ReviewID)
			return map[string]any{"points": points, "ledgerId": orNil(id)}, err
		case "signup":
			return s.GrantSignup(ctx, tx, c.CustomerID)
		case "firstOrder":
			return s.GrantFirstOrder(ctx, tx, c.OrderID)
		case "rewards":
			earned, bonus, err := s.PostPaidOrderRewards(ctx, tx, c.OrderID, c.Now, loyalty.StoreFacts{Name: "Shop", Currency: "USD"})
			return map[string]any{"earned": earned, "bonus": bonus}, err
		case "birthday":
			granted, next, err := s.GrantBirthdays(ctx, tx, c.Now, c.After, c.Limit)
			return map[string]any{"granted": granted, "next": orNil(next)}, err
		case "reverseBonus":
			reversed, shortfall, found, err := s.ReverseBonus(ctx, tx, c.LedgerID, actor, "note")
			if err != nil || !found {
				return nil, err
			}
			return map[string]any{"reversed": reversed, "shortfall": shortfall}, nil
		case "snapshot":
			var metadata json.RawMessage
			if err := tx.QueryRow(ctx, `SELECT metadata FROM "order" WHERE id = $1`, c.OrderID).Scan(&metadata); err != nil && !tenancy.NoRows(err) {
				return nil, err
			}
			snap := loyalty.OrderSnapshot(metadata)
			if snap == nil {
				return []any{nil, nil}, nil
			}
			points, ok := loyalty.EditedEarnTarget(snap, c.Merchandise)
			if !ok {
				return []any{snap, nil}, nil
			}
			return []any{snap, points}, nil
		}
		return nil, errors.New("unknown call " + o.Op)
	})
}
