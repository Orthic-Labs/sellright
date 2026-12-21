package reservation_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func record(ctx context.Context, tx *tenancy.Tx, action string, t reservation.Transition) error {
	var from any
	if t.From != "" {
		from = t.From
	}
	b, err := json.Marshal(map[string]any{"from": from, "to": t.To, "cause": t.Cause, "owner": t.Reservation.OwnerKey, "state": t.Reservation.State})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, 'test', 'order', $2, $3, $4::text::jsonb)",
		tx.StoreID(), t.Reservation.OrderID, action, string(b))
	return err
}

// projections are the ones the oracle registers: the second fails for owners named bad* and sql*.
func projections() []reservation.Projection {
	return []reservation.Projection{
		{PolicyID: "first", OnTransition: func(ctx context.Context, tx *tenancy.Tx, t reservation.Transition) error {
			return record(ctx, tx, "first", t)
		}},
		{PolicyID: "second", OnTransition: func(ctx context.Context, tx *tenancy.Tx, t reservation.Transition) error {
			if err := record(ctx, tx, "second", t); err != nil {
				return err
			}
			if strings.HasPrefix(t.Reservation.OwnerKey, "bad") && t.To != reservation.Held {
				panic("projection failed") // a runtime error, not a returned one, must be contained too
			}
			if strings.HasPrefix(t.Reservation.OwnerKey, "sql") && t.To == reservation.Consumed {
				_, err := tx.Exec(ctx, "SELECT 1/0")
				return err
			}
			return nil
		}},
	}
}

// releaseCredit stands in for the account-credit package, with the rows that package writes on a cancellation.
func releaseCredit(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	_, err := tx.Exec(ctx, `WITH hold AS (UPDATE account_credit_transaction SET status = 'VOID' WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING' RETURNING *)
		INSERT INTO account_credit_transaction (store_id, account_credit_id, order_id, order_code, kind, status, amount, delta, idempotency_key, related_transaction_id, reason)
		SELECT store_id, account_credit_id, order_id, order_code, 'RELEASE', 'POSTED', amount, 0, 'release:' || id, id, 'Order cancelled' FROM hold`, tx.StoreID(), orderID)
	return err
}

func service(t *testing.T, db *tenancy.DB, locker *locks.Locker, p ...reservation.Projection) *reservation.Service {
	t.Helper()
	s, err := reservation.New(db, locker, releaseCredit, quiet, p...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type op struct {
	Op, OrderID, SQL, Reason, OperationID string
	Disc                                  bool
	PaymentID, RefundID                   *string
	Filter                                reservation.Filter
	In                                    struct {
		Kind, OwnerKey string
		Holder         json.RawMessage
		Rofr           bool
		ExpiresAt      *time.Time
	}
	Out             []string
	Error, SQLState string
}

func text(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func list(rows []reservation.Row) []string {
	out := []string{}
	for _, r := range rows {
		var holder any
		_ = json.Unmarshal(r.Holder, &holder)
		var b strings.Builder
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		_ = e.Encode(holder)
		parts := []string{r.OrderID, r.Kind, r.OwnerKey, string(r.State), strings.TrimSpace(b.String()), fmt.Sprint(r.ReleaseOnFullRefund), fmt.Sprint(r.ReleasedUnverified),
			text(r.ReleaseReason), text(r.ConsumedPaymentID), text(r.ConsumedOperationID)}
		for _, d := range []*time.Time{r.ExpiresAt, r.ReleaseRequestedAt, r.ReleasedAt, r.ConsumedAt, r.ProviderTerminalAt} {
			if d == nil {
				parts = append(parts, "0")
			} else {
				parts = append(parts, "1")
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
	slices.Sort(out)
	return out
}

// The scenarios are random lifecycles run by the TypeScript service (testdata/README.md). Every result, error and final
// row must match. ENGINE_RESERVATION_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	path := os.Getenv("ENGINE_RESERVATION_CORPUS")
	if path == "" {
		path = "testdata/scenarios.jsonl"
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	owner, db := testdb.Owner(t), testdb.Open(t, "4")
	locker := locks.New(db)
	s := service(t, db, locker, projections()...)
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	scenarios, ops, bad := 0, 0, 0
	seen := map[string]int{}
	for sc.Scan() {
		var c struct {
			Store, Dump, Final string
			Seed               []string
			Ops                []op
		}
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		scenarios++
		for _, sql := range c.Seed {
			if _, err := owner.Exec(t.Context(), sql); err != nil {
				t.Fatal(err)
			}
		}
		for i, o := range c.Ops {
			ops++
			got, err := runOp(t.Context(), db, locker, s, c.Store, o)
			seen[o.Op]++
			if err != nil {
				seen[o.Op+"!"]++
			}
			if msg := compare(o, got, err); msg != "" {
				if bad++; bad <= 5 {
					t.Errorf("%s step %d %s: %s", c.Store, i, o.Op, msg)
				}
				break // later steps start from different rows
			}
		}
		var final string
		if err := owner.QueryRow(t.Context(), c.Dump).Scan(&final); err != nil {
			t.Fatal(err)
		}
		if final != c.Final {
			if bad++; bad <= 5 {
				t.Errorf("%s final rows\n got: %s\nwant: %s", c.Store, final, c.Final)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"reserve", "consume", "consume!", "settle", "release", "providerTerminal", "refund", "override", "override!", "purge", "purge!", "adopt", "fullRefund"} {
		if seen[k] == 0 {
			t.Errorf("the corpus holds no %s case", k)
		}
	}
	t.Logf("%d scenarios, %d operations, %d mismatches", scenarios, ops, bad)
}

func compare(o op, got []string, err error) string {
	switch {
	case o.SQLState != "" && tenancy.SQLState(err) != o.SQLState, o.Error != "" && (err == nil || err.Error() != o.Error), o.SQLState+o.Error == "" && err != nil:
		return fmt.Sprintf("error: got %v, want %s%s", err, o.SQLState, o.Error)
	case err == nil && !slices.Equal(got, o.Out):
		return fmt.Sprintf("result\n got: %q\nwant: %q", got, o.Out)
	}
	return ""
}

func runOp(ctx context.Context, db *tenancy.DB, locker *locks.Locker, s *reservation.Service, store string, o op) (out []string, err error) {
	type lockedFn = func(context.Context, *tenancy.Tx, *locks.Held) ([]reservation.Row, error)
	subject := []locks.Subject{locks.OrderSubject{OrderID: o.OrderID}}
	under := func(fn lockedFn) ([]string, error) {
		err := locker.WithLockedSet(ctx, store, subject, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
			rows, err := fn(ctx, tx, held)
			out = list(rows)
			return err
		})
		return out, err
	}
	in := func(fn func(context.Context, *tenancy.Tx) ([]string, error)) ([]string, error) {
		err := db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			out, err = fn(ctx, tx)
			return err
		})
		return out, err
	}
	request := reservation.Request{OrderID: o.OrderID, Kind: o.In.Kind, OwnerKey: o.In.OwnerKey, ReleaseOnFullRefund: o.In.Rofr, ExpiresAt: o.In.ExpiresAt}
	if string(o.In.Holder) != "null" {
		request.Holder = o.In.Holder
	}
	settlement := reservation.Settlement{OrderID: o.OrderID, PaymentID: o.PaymentID, OperationID: o.OperationID}
	switch o.Op {
	case "state", "attempt", "attemptStatus", "payment":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			_, err := tx.Exec(ctx, o.SQL)
			return nil, err
		})
	case "reserve":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			row, err := s.Reserve(ctx, tx, h, request)
			return []reservation.Row{row}, err
		})
	case "adopt":
		covers := false
		out, err = under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			row, err := s.Reserve(ctx, tx, h, request)
			if err == nil {
				covers, err = locker.Covers(ctx, tx, subject)
			}
			return []reservation.Row{row}, err
		})
		return append(out, fmt.Sprint(covers)), err
	case "consume":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.Consume(ctx, tx, h, settlement)
		})
	case "settle":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			rows, err := s.ConsumeForSettlement(ctx, tx, settlement)
			return list(rows), err
		})
	case "requestRelease":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.RequestRelease(ctx, tx, h, o.OrderID, o.Reason)
		})
	case "settleRelease":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.SettleRelease(ctx, tx, h, o.OrderID, o.Disc)
		})
	case "release":
		var pending []reservation.Row
		out, err = under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) (released []reservation.Row, err error) {
			released, pending, err = s.Release(ctx, tx, h, o.OrderID, o.Reason, o.Disc)
			return released, err
		})
		return append(append(out, "pending"), list(pending)...), err
	case "providerTerminal":
		rows, err := s.SettleOrderReleases(ctx, store, o.OrderID)
		return list(rows), err
	case "refund":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			rows, deferred, err := s.ReleaseOnFullRefundInSet(ctx, tx, o.OrderID, o.RefundID)
			return append(list(rows), fmt.Sprint(deferred)), err
		})
	case "fullRefund":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.ReleaseOnFullRefund(ctx, tx, h, o.OrderID)
		})
	case "override":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.OverrideRelease(ctx, tx, h, o.OrderID, o.Reason)
		})
	case "purge":
		return under(func(ctx context.Context, tx *tenancy.Tx, h *locks.Held) ([]reservation.Row, error) {
			return s.Purge(ctx, tx, h, o.OrderID)
		})
	case "purgeBlocked":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			b, err := reservation.PurgeBlocked(ctx, tx, o.OrderID, o.Disc)
			return []string{fmt.Sprint(b)}, err
		})
	case "quiescent":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			b, err := reservation.ProviderQuiescent(ctx, tx, o.OrderID, o.Disc)
			return []string{fmt.Sprint(b)}, err
		})
	case "open":
		return in(func(ctx context.Context, tx *tenancy.Tx) ([]string, error) {
			rows, err := reservation.FindOpen(ctx, tx, o.Filter)
			return list(rows), err
		})
	case "pendingRelease":
		b, err := s.HasPendingRelease(ctx, store, o.OrderID)
		return []string{fmt.Sprint(b)}, err
	}
	return nil, errors.New("unknown operation " + o.Op)
}
