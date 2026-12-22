package credit_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cart/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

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

var random = regexp.MustCompile(`^hold:[0-9a-f-]{36}$`)

// stable drops what the clock and the random generator decide. A nil row is null.
func stable[T any](row *T) any {
	if row == nil {
		return nil
	}
	b, _ := json.Marshal(row)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["createdAt"], m["updatedAt"] = nil, nil
	if k, ok := m["idempotencyKey"].(string); ok {
		m["idempotencyKey"] = random.ReplaceAllString(k, "hold:*")
	}
	return m
}

// The scenarios are random account histories of the TypeScript service (testdata/README.md): results, errors, the order
// and account rows left locked, and all rows must match. ENGINE_CREDIT_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	db := testdb.Open(t, "4")
	s := credit.New(locks.New(db), quiet)
	want := []string{"reserve", "reserve!", "redeem", "redeem!", "redeemAfter", "releaseCancelled", "releaseCancelled!", "releaseCoupon", "adjust", "adjust!", "disable", "disable!", "issue", "issue!", "preview", "current", "find"}
	replay.Run(t, owner(t), db, "scenarios.jsonl.gz", "ENGINE_CREDIT_CORPUS", want, func(ctx context.Context, tx *tenancy.Tx, o *replay.Op) (any, error) {
		var c struct {
			SQL, OrderID, AccountID, PromotionID, Code, Currency, Phase string
			OperationKey, Actor, Reason                                 string
			Amount, Delta                                               int64
			Disabled, IncludeInactive                                   bool
			Now                                                         *time.Time
			Allocation                                                  json.RawMessage
			Input                                                       credit.IssueRequest
		}
		if err := o.Decode(&c); err != nil {
			return nil, err
		}
		var now time.Time
		if c.Now != nil {
			now = *c.Now
		}
		op := credit.Operator{Key: c.OperationKey, Actor: c.Actor, Reason: c.Reason}
		allocation := func() credit.Allocation {
			a, err := credit.ParseAllocation(c.Allocation)
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		switch o.Op {
		case "sql":
			_, err := tx.Exec(ctx, c.SQL)
			return nil, err
		case "reserve":
			e, err := s.Reserve(ctx, tx, c.OrderID, c.AccountID, c.Amount, now)
			return stable(e), err
		case "redeem":
			e, err := s.Redeem(ctx, tx, c.OrderID, c.Amount, allocation())
			return stable(e), err
		case "redeemAfter":
			e, failed := s.RedeemAfterSettlement(ctx, tx, c.OrderID, c.Amount, allocation())
			if failed != nil {
				return failed, nil
			}
			return map[string]any{"ok": true, "value": stable(e)}, nil
		case "releaseCancelled":
			return s.ReleaseCancelled(ctx, tx, c.OrderID)
		case "releaseCoupon":
			return s.ReleaseRemovedCoupon(ctx, tx, c.OrderID, c.Code)
		case "adjust":
			a, err := s.Adjust(ctx, tx, c.AccountID, c.Delta, op)
			return stable(a), err
		case "disable":
			a, err := s.SetDisabled(ctx, tx, c.AccountID, c.Disabled, op)
			return stable(a), err
		case "issue":
			i, err := s.Issue(ctx, tx, c.Input)
			if err != nil {
				return nil, err
			}
			code := i.Code
			if strings.HasPrefix(code, "ACC-") && len(code) == 28 {
				code = "ACC-*"
			}
			return map[string]any{"account": stable(i.Account), "code": code, "created": i.Created}, nil
		case "manual":
			var in struct {
				OrderLineID             string
				Quantity, ExpectedCents int64
			}
			if err := o.Decode(&in); err != nil {
				return nil, err
			}
			e, err := s.RestoreManual(ctx, tx, credit.ManualReturn{AccountID: c.AccountID, OrderID: c.OrderID, OrderLineID: in.OrderLineID, Quantity: in.Quantity, ExpectedCents: in.ExpectedCents, Operator: op})
			return stable(e), err
		case "prepareEdit", "postEdit":
			var in struct {
				EditID string
				Lines  []money.FundingTargetLine
			}
			if err := o.Decode(&in); err != nil {
				return nil, err
			}
			run := s.PostEdit
			if o.Op == "prepareEdit" {
				run = func(ctx context.Context, tx *tenancy.Tx, orderID, editID string, lines []money.FundingTargetLine) (*credit.EditFunding, error) {
					return s.PrepareEdit(ctx, tx, orderID, editID, lines, nil)
				}
			}
			f, err := run(ctx, tx, c.OrderID, in.EditID, in.Lines)
			if err != nil || f == nil {
				return nil, err
			}
			keys := [][]any{}
			for _, p := range f.Plan.Postings {
				keys = append(keys, []any{p.IdempotencyKey, p.Quantity, p.Amount, p.Allocation})
			}
			return map[string]any{"digest": f.Plan.RequestDigest, "state": f.Plan.State, "allocation": f.Plan.Allocation, "keys": keys}, nil
		case "evidence":
			e, err := credit.ReadEvidence(ctx, tx, c.OrderID)
			if err != nil || e == nil {
				return nil, err
			}
			digest, err := money.EditRefundsDigest(e.Refunds, nil)
			return map[string]any{"refunds": digest, "sources": len(e.Sources), "account": e.Redemption.AccountCreditID, "history": len(e.History)}, err
		case "preview":
			return credit.PreviewAvailable(ctx, tx, c.Code, c.Currency, c.OrderID, now)
		case "current":
			return credit.CurrentDiscount(ctx, tx, c.PromotionID, c.Currency, c.OrderID, c.Phase, now)
		case "find":
			a, _, err := credit.FindByCode(ctx, tx, c.Code, now, c.IncludeInactive)
			return stable(a), err
		}
		return nil, errors.New("unknown call " + o.Op)
	})
}
