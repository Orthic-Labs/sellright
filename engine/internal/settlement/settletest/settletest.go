// Package settletest replays scenarios recorded from the TypeScript engine (scripts/oracle/settlement-lib.ts) against
// this one and compares every answer and every row of the store. Only tests import it.
package settletest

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

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Owner runs SQL as the database owner: it seeds rows and reads all of a store's rows back.
type Owner struct {
	Exec func(sql string) error
	// Texts returns the first column of every row as text.
	Texts func(sql string, args ...any) ([]string, error)
}

// Engine is a settlement service with scripted policies and stand-ins for the packages ported elsewhere.
type Engine struct {
	*settlement.Service
	Rewarded []settlement.PaidOrderRewards
	Deferred []string
}

// RedeemAfterSettlement is the script of settlement-lib.ts: it notes what it was asked for and fails when told to.
func (e *Engine) RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, in settlement.CreditRedemption) (*settlement.CreditReconciliation, error) {
	if err := note(ctx, tx, in.OrderID, "redeemed", map[string]any{"appliedAmount": in.AppliedAmount, "allocation": in.Allocation}); err != nil {
		return nil, err
	}
	var m struct{ Credit string }
	_ = json.Unmarshal(metadata(ctx, tx, in.OrderID), &m)
	if m.Credit != "" {
		return &settlement.CreditReconciliation{OrderID: in.OrderID, ErrorCode: m.Credit}, nil
	}
	return nil, nil
}

func (e *Engine) PostPaidOrderRewards(_ context.Context, _ *tenancy.Tx, in settlement.PaidOrderRewards) error {
	e.Rewarded = append(e.Rewarded, in)
	return nil
}

func (e *Engine) SettleDeferredEditEarn(_ context.Context, _ *tenancy.Tx, orderID string) error {
	e.Deferred = append(e.Deferred, orderID)
	return nil
}

// ActivatePreparedOrderEdit is the script of settlement-lib.ts.
func (e *Engine) ActivatePreparedOrderEdit(ctx context.Context, tx *tenancy.Tx, in settlement.EditActivation) (bool, error) {
	var m struct{ Activate *string }
	if err := json.Unmarshal(metadata(ctx, tx, in.OrderID), &m); err != nil || m.Activate == nil {
		return false, nil
	}
	if *m.Activate == "fail" {
		return false, errors.New("activation failed")
	}
	if err := note(ctx, tx, in.OrderID, "activated", map[string]any{"paymentId": in.PaymentID, "attempt": in.PaymentAttemptID}); err != nil {
		return false, err
	}
	for _, sql := range []string{`UPDATE order_edit SET settlement = settlement || '{"phase":"activated"}'::jsonb WHERE order_id = $1 AND settlement ? 'phase'`,
		`UPDATE "order" SET metadata = metadata - 'activate' WHERE id = $1`} {
		if _, err := tx.Exec(ctx, sql, in.OrderID); err != nil {
			return false, err
		}
	}
	return true, nil
}

// New builds the engine with the environment the oracle ran under. change may adjust the dependencies.
func New(t testing.TB, db *tenancy.DB, change func(*settlement.Deps), policies ...policy.Policy) *Engine {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fatal := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	registry, err := policy.NewRegistry(policies...)
	fatal(err)
	locker := locks.New(db, registry.LockPlans()...)
	holds, err := reservation.New(db, locker, func(context.Context, *tenancy.Tx, string) error { return nil }, log, registry.Projections()...)
	fatal(err)
	host, err := policy.NewHost(registry, locker, holds)
	fatal(err)
	fx, err := effects.New(effects.Config{StorefrontURL: "https://default.example.com", SMTPFrom: "orders@default.example.com", FromByApp: "one=One <one@example.com>;two=x",
		NameByApp: "one=The One", StorefrontBy: "one=https://one.example.com/shop", AdminSessionIdleHours: 12,
		DevicePolicies: map[string]effects.DevicePolicy{"pooled": {Marker: "pools-v1", PooledSeats: true}}})
	fatal(err)
	e := &Engine{}
	d := settlement.Deps{DB: db, Locker: locker, Reservations: holds, Policies: host, Effects: fx, Credit: e, Edits: e, Rewards: e, Log: log}
	if change != nil {
		change(&d)
	}
	e.Service, err = settlement.New(d)
	fatal(err)
	return e
}

type failure struct {
	SQLState, Error string
	Veto            *struct{ Code, State *string }
	Refusal         *struct {
		Status int
		Code   string
		Extra  map[string]any
	}
}

type op struct {
	Op, SQL, Kind, ID, Lock, Class, Disposition, OrderID, Method, EditID, Provider, Purpose, Origin, Coupon, Admin, Missing, Answer string
	Fact                                                                                                                            *settlement.ProviderFact `json:"-"`
	AttemptID, Reason                                                                                                               *string
	Decision                                                                                                                        *settlement.OperatorDecision
	Mutations, Effects                                                                                                              []json.RawMessage
	Deferred, Linked, Prior                                                                                                         bool
	Amount                                                                                                                          *int64
	GrandTotal                                                                                                                      int64
	Result                                                                                                                          gateway.PaymentResult
	Match                                                                                                                           settlement.EditMatch
	Raw                                                                                                                             json.RawMessage

	Out  json.RawMessage
	Fail *failure
}

func (o *op) UnmarshalJSON(b []byte) error {
	type plain op
	aux := struct {
		*plain
		Provider json.RawMessage
	}{plain: (*plain)(o)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	if len(aux.Provider) > 0 && aux.Provider[0] == '{' {
		return json.Unmarshal(aux.Provider, &o.Fact)
	}
	if len(aux.Provider) > 0 {
		return json.Unmarshal(aux.Provider, &o.Provider)
	}
	return nil
}

type scenario struct {
	Name, Store string
	At          int64
	Seed        []string
	Ops         []op
	Final       map[string][]any
}

// Counts is what a replay covered.
type Counts struct{ Scenarios, Ops, Rows, Mismatches int }

// Replay runs the corpus at path, or at the file env names, and fails t on any difference.
func Replay(t *testing.T, path, env string, db *tenancy.DB, owner Owner, need []string) Counts {
	t.Helper()
	if p := os.Getenv(env); p != "" {
		path, need = p, nil // a random file need not hold every case
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	e := New(t, db, nil, Scripted("alpha"), Scripted("beta"))
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<26)
	var n Counts
	seen := map[string]bool{}
	bad := func(format string, args ...any) {
		if n.Mismatches++; n.Mismatches <= 12 {
			t.Errorf(format, args...)
		}
	}
	for lines.Scan() {
		var s scenario
		if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		n.Scenarios++
		at := time.Now()
		for _, sql := range s.Seed {
			if err := owner.Exec(sql); err != nil {
				t.Fatalf("%s: %v", s.Name, err)
			}
		}
		outs := make([]any, len(s.Ops))
		for i, o := range s.Ops {
			n.Ops++
			got, err := e.run(t.Context(), db, s.Store, o)
			if tag := o.Op + ":" + o.Kind; err != nil {
				seen[tag+"!"] = true
			} else {
				seen[tag] = true
			}
			if msg := compareFailure(o.Fail, err); msg != "" {
				bad("%s, step %d %s %s: %s", s.Name, i, o.Op, o.Kind, msg)
			} else if err == nil {
				outs[i] = plain(got)
			}
		}
		rows, err := dump(owner, s.Store)
		if err != nil {
			t.Fatal(err)
		}
		want, got := normalizer(s.Final, time.UnixMilli(s.At)), normalizer(rows, at)
		for i, o := range s.Ops {
			if o.Fail == nil && outs[i] != nil {
				if w, g := want.text(plain(o.Out)), got.text(outs[i]); w != g {
					bad("%s, step %d %s %s\n got: %s\nwant: %s", s.Name, i, o.Op, o.Kind, g, w)
				}
			}
		}
		for _, table := range union(want.rows, got.rows) {
			w, g := want.rows[table], got.rows[table]
			n.Rows += len(w)
			if !slices.Equal(w, g) {
				extra, missing := only(g, w), only(w, g)
				if len(extra) == 1 && len(missing) == 1 {
					extra[0], missing[0] = excerpt(extra[0], missing[0])
				}
				bad("%s, table %s\n got: %s\nwant: %s", s.Name, table, strings.Join(extra, "\n      "), strings.Join(missing, "\n      "))
			}
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range need {
		if !seen[k] {
			t.Errorf("the corpus holds no %q case", k)
		}
	}
	t.Logf("%d scenarios, %d operations, %d rows compared, %d mismatches", n.Scenarios, n.Ops, n.Rows, n.Mismatches)
	return n
}

// excerpt cuts two long rows down to the part around their first difference. The row's own name always differs.
func excerpt(a, b string) (string, string) {
	a, b = rowName.ReplaceAllString(a, ""), rowName.ReplaceAllString(b, "")
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	cut := func(s string) string { return s[max(0, at-120):min(len(s), at+120)] }
	return cut(a), cut(b)
}

func compareFailure(want *failure, err error) string {
	if want == nil {
		if err != nil {
			return "unexpected error: " + err.Error()
		}
		return ""
	}
	if err == nil {
		return "no error, want " + want.Error + want.SQLState
	}
	if want.SQLState != "" {
		if got := tenancy.SQLState(err); got != want.SQLState {
			return fmt.Sprintf("error %v, want SQLSTATE %s", err, want.SQLState)
		}
		return ""
	}
	text := strings.Split(err.Error(), "\n")[0]
	if text != want.Error {
		return fmt.Sprintf("error %q, want %q", text, want.Error)
	}
	var veto *policy.VetoError
	if errors.As(err, &veto) != (want.Veto != nil) || veto != nil && (veto.Veto.Code != *want.Veto.Code || value(veto.Veto.State) != value(want.Veto.State)) {
		return "a different veto"
	}
	var refusal *policy.RefusalError
	if errors.As(err, &refusal) != (want.Refusal != nil) || refusal != nil && (refusal.Refusal.Status != want.Refusal.Status || refusal.Refusal.Code != want.Refusal.Code ||
		fmt.Sprint(refusal.Refusal.Extra) != fmt.Sprint(want.Refusal.Extra)) {
		return "a different refusal"
	}
	return ""
}

func value(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func dump(owner Owner, store string) (map[string][]any, error) {
	tables, err := owner.Texts(`SELECT c.table_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	out := map[string][]any{}
	for _, table := range tables {
		rows, err := owner.Texts(`SELECT to_jsonb(x)::text FROM "`+table+`" x WHERE store_id = $1`, store)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[table] = append(out[table], plain(json.RawMessage(r)))
		}
	}
	return out, nil
}

func (e *Engine) run(ctx context.Context, db *tenancy.DB, store string, o op) (out any, err error) {
	under := func(orderID string, fn func(context.Context, *tenancy.Tx, *locks.Held) error) error {
		return e.Locker.WithLockedSet(ctx, store, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, fn)
	}
	in := func(fn func(context.Context, *tenancy.Tx) error) error {
		if o.Lock != "" {
			return under(o.Lock, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error { return fn(ctx, tx) })
		}
		return db.WithStore(ctx, store, fn)
	}
	hosted := func(fn func(context.Context, *tenancy.Tx, *locks.Held, policy.Order) error) error {
		return under(o.OrderID, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
			order, err := orderOf(ctx, tx, o.OrderID)
			if err != nil {
				return err
			}
			return fn(ctx, tx, held, order)
		})
	}
	switch o.Op {
	case "sql", "due":
		return nil, in(func(ctx context.Context, tx *tenancy.Tx) error { _, err := tx.Exec(ctx, o.SQL); return err })
	case "record":
		operation, err := o.operation()
		if err != nil {
			return nil, err
		}
		var r settlement.Recorded
		err = in(func(ctx context.Context, tx *tenancy.Tx) error { r, err = e.Record(ctx, tx, operation); return err })
		var credit any
		if r.Credit != nil {
			credit = r.Credit.ErrorCode
		}
		return map[string]any{"created": r.Created, "replayed": r.Replayed, "op": orNil(r.OperationRowID), "payment": orNil(r.PaymentID), "invoicePayment": orNil(r.InvoicePaymentID),
			"effects": append([]string{}, r.EffectIDs...), "class": r.Class, "credit": credit}, err
	case "apply":
		var r settlement.PaymentApplied
		err = in(func(ctx context.Context, tx *tenancy.Tx) error {
			r, err = e.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: o.OrderID, Method: o.Method, Result: o.Result, Amount: o.Amount, EditID: o.EditID, PaymentAttemptID: o.AttemptID})
			return err
		})
		return map[string]any{"order": r.Order, "payment": r.Payment}, err
	case "work":
		seen := []string{}
		for range 8 {
			claimed, err := e.Claim(ctx, store, 50)
			if err != nil || len(claimed) == 0 {
				return seen, err
			}
			for _, x := range claimed {
				outcome, err := e.Process(ctx, store, x)
				if err != nil {
					return nil, err
				}
				seen = append(seen, string(x.Kind)+":"+string(outcome))
			}
		}
		return seen, nil
	case "attention":
		seen := []string{}
		err = in(func(ctx context.Context, tx *tenancy.Tx) error {
			rows, err := settlement.NeedingAttention(ctx, tx, 100)
			for _, x := range rows {
				seen = append(seen, string(x.Kind)+":"+string(x.Status))
			}
			slices.Sort(seen)
			return err
		})
		return seen, err
	case "requeue":
		err = in(func(ctx context.Context, tx *tenancy.Tx) error {
			var id string
			err := tx.QueryRow(ctx, "SELECT id::text FROM order_pending_effect WHERE effect_kind = $1 AND status = 'terminal' LIMIT 1", o.Kind).Scan(&id)
			if tenancy.NoRows(err) {
				return nil
			}
			if err == nil {
				out, err = settlement.Requeue(ctx, tx, id)
			}
			return err
		})
		return out, err
	case "approve":
		id := o.Missing
		if err := db.WithStore(ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "SELECT id::text FROM order_pending_effect WHERE effect_kind = $1 LIMIT 1", o.Kind).Scan(&id)
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}); err != nil {
			return nil, err
		}
		r, err := e.ApproveIssuance(ctx, store, id, settlement.Approver{AdminUserID: o.Admin, Email: "boss@example.com"})
		return map[string]any{"effect": r.EffectID, "order": r.OrderID, "now": r.ApprovedNow, "status": r.Status}, err
	case "due_amount":
		err = in(func(ctx context.Context, tx *tenancy.Tx) error {
			due, err1 := orderstate.AmountDue(ctx, tx, o.OrderID, o.GrandTotal)
			unresolved, err2 := orderstate.HasUnresolvedPayment(ctx, tx, o.OrderID)
			confirmable, err3 := orderstate.HasConfirmableIntent(ctx, tx, o.OrderID)
			out = []any{due, unresolved, confirmable}
			return errors.Join(err1, err2, err3)
		})
		return out, err
	case "classify":
		var history settlement.InvoiceHistory = settlement.LocalInvoiceHistory{}
		if o.Answer != "" {
			history = answered(o.Answer)
		}
		class, hold, err := settlement.ClassifyInvoice(ctx, nil, history, settlement.InvoiceKey{LicenceLinked: o.Linked, PriorFirstCycle: o.Prior}, o.Reason)
		return []any{class, orNil(hold)}, err
	case "retry_edit":
		err = under(o.OrderID, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			r, err := e.RetryPreparedEdit(ctx, tx, o.OrderID, o.Match)
			if r != nil {
				out = map[string]any{"attempt": r.PaymentAttemptID, "payment": r.PaymentID, "order": r.Order}
			}
			return err
		})
		return out, err
	case "attempt":
		err = hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, order policy.Order) error {
			if err := e.Policies.CheckAttempt(ctx, tx, held, policy.Provider(o.Provider), policy.Purpose(o.Purpose), order); err != nil {
				return err
			}
			rows, err := policy.ReservationsOf(ctx, tx, o.OrderID)
			out = holdNames(rows)
			return err
		})
		return out, err
	case "placement":
		return nil, in(func(ctx context.Context, tx *tenancy.Tx) error {
			order, err := orderOf(ctx, tx, o.OrderID)
			if err != nil {
				return err
			}
			return e.Policies.CheckPlacement(ctx, tx, policy.Provider(o.Provider), order)
		})
	case "capture":
		err = hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, order policy.Order) error {
			d, err := e.Policies.BeforeCapture(ctx, tx, policy.CaptureInput{Order: order, Held: held})
			out = []any{d.Action, orNil(d.Reason)}
			return err
		})
		return out, err
	case "shape":
		err = hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, order policy.Order) error {
			d, err := e.Policies.ShapeResponse(ctx, tx, policy.ResponseInput{Order: order, Held: held})
			if d != nil {
				out = []any{d.Code, d.Message, d.State}
			}
			return err
		})
		return out, err
	}
	extensions, extensionErr := e.Policies.ParseExtensions(notNull(o.Raw))
	switch o.Op {
	case "extensions":
		if extensionErr != nil {
			return map[string]any{"refused": extensionErr.Error()}, nil
		}
		blocks := map[string]any{}
		for _, x := range extensions {
			blocks[x.PolicyID] = x.Value
		}
		return blocks, nil
	case "eligibility":
		return nil, hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, _ policy.Order) error {
			return e.Policies.CheckoutEligibility(ctx, tx, policy.EligibilityInput{Currency: "USD", Intent: policy.RequestIntent{CouponCode: o.Coupon}, Held: held}, extensions)
		})
	case "checkout":
		err = hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, order policy.Order) error {
			r, err := e.Policies.OnCheckoutOrder(ctx, tx, policy.CheckoutOrderInput{Order: order, Held: held}, extensions)
			adjustments := []string{}
			for _, a := range r.Adjustments {
				adjustments = append(adjustments, fmt.Sprintf("%s|%s|%s|%d", a.PolicyID, a.Code, a.Label, a.Amount))
			}
			out = map[string]any{"metadata": r.Metadata, "adjustments": adjustments, "replace": r.ReplacePromotion}
			return err
		})
		return out, err
	case "replay":
		err = hosted(func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, order policy.Order) error {
			r, err := e.Policies.CheckoutReplay(ctx, tx, policy.ReplayInput{Existing: order, Origin: policy.ReplayOrigin(o.Origin), Held: held}, nil)
			if err != nil {
				return err
			}
			if r != nil {
				out = map[string]any{"status": r.Status, "code": r.Code, "message": r.Message}
				return nil
			}
			prints, err := e.Policies.LegacyFingerprints(ctx, tx, policy.FingerprintInput{Existing: order, Origin: policy.IdempotencyKey, Held: held}, nil)
			out = map[string]any{"fingerprints": append([]string{}, prints...)}
			return err
		})
		return out, err
	}
	return nil, errors.New("unknown operation " + o.Op)
}

type answered string

func (a answered) Disposition(context.Context, *tenancy.Tx, settlement.InvoiceKey, settlement.Classification) (settlement.InvoiceDecision, error) {
	return settlement.InvoiceDecision{}, nil
}

func (a answered) InitialInvoice(context.Context, *tenancy.Tx, settlement.InvoiceKey) (settlement.InitialInvoice, error) {
	return settlement.InitialInvoice(a), nil
}

func notNull(raw json.RawMessage) json.RawMessage {
	if string(raw) == "null" {
		return nil
	}
	return raw
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func orderOf(ctx context.Context, tx *tenancy.Tx, id string) (o policy.Order, err error) {
	o = policy.Order{ID: id, StoreID: tx.StoreID()}
	err = tx.QueryRow(ctx, `SELECT code, state::text, currency, grand_total, customer_id::text, metadata FROM "order" WHERE id = $1 FOR UPDATE`, id).
		Scan(&o.Code, &o.State, &o.Currency, &o.GrandTotal, &o.CustomerID, &o.Metadata)
	return o, err
}

func (o op) operation() (settlement.Operation, error) {
	out := settlement.Operation{Kind: settlement.Kind(o.Kind), ID: o.ID, Provider: o.Fact, Class: settlement.Classification(o.Class), Decision: o.Decision,
		Disposition: o.Disposition, OrderID: o.OrderID, Deferred: o.Deferred}
	for _, raw := range o.Mutations {
		m, err := mutation(raw)
		if err != nil {
			return out, err
		}
		out.Mutations = append(out.Mutations, m)
	}
	for _, raw := range o.Effects {
		var e struct {
			Kind    settlement.EffectKind
			Payload json.RawMessage
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return out, err
		}
		p, err := payload(e.Kind, e.Payload)
		if err != nil {
			return out, err
		}
		out.Effects = append(out.Effects, settlement.EffectRequest{Payload: p})
	}
	return out, nil
}

func as[P settlement.Payload](raw json.RawMessage) (settlement.Payload, error) {
	var p P
	err := json.Unmarshal(raw, &p)
	return p, err
}

func payload(k settlement.EffectKind, raw json.RawMessage) (settlement.Payload, error) {
	switch k {
	case settlement.LicenseIssue:
		return as[settlement.LicenseIssuePayload](raw)
	case settlement.LicenseExtend:
		return as[settlement.LicenseExtendPayload](raw)
	case settlement.EditReconcile:
		return as[settlement.EditReconcilePayload](raw)
	case settlement.LoyaltyEarn:
		return as[settlement.LoyaltyEarnPayload](raw)
	case settlement.Notification:
		return as[settlement.NotificationPayload](raw)
	case settlement.EntitlementReversal:
		return as[settlement.EntitlementReversalPayload](raw)
	case settlement.AdminReview:
		return as[settlement.AdminReviewPayload](raw)
	}
	return nil, fmt.Errorf("unknown effect kind %q", k)
}

func mutation(raw json.RawMessage) (settlement.Mutation, error) {
	var m struct {
		Type                        settlement.MutationType
		Rows                        []json.RawMessage
		Row                         json.RawMessage
		OrderID, PaymentID          string
		PlacedAt                    time.Time
		GatewayMode, GatewayAccount *string
		Next                        map[string]json.RawMessage
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	switch m.Type {
	case settlement.PaymentInsertType:
		out := settlement.InsertPayments{}
		for _, r := range m.Rows {
			var p settlement.Payment
			if err := json.Unmarshal(r, &p); err != nil {
				return nil, err
			}
			out.Rows = append(out.Rows, p)
		}
		return out, nil
	case settlement.OrderInsertType:
		out := settlement.InsertOrders{}
		for _, r := range m.Rows {
			o := settlement.NewOrder{Currency: "USD"}
			if err := json.Unmarshal(r, &o); err != nil {
				return nil, err
			}
			out.Rows = append(out.Rows, o)
		}
		return out, nil
	case settlement.PaymentStateType:
		out := settlement.AdvancePayment{PaymentID: m.PaymentID, Metadata: m.Next["metadata"], KeepMetadata: m.Next["metadata"] == nil, KeepErrorMessage: m.Next["errorMessage"] == nil}
		return out, errors.Join(json.Unmarshal(m.Next["state"], &out.State), func() error {
			if out.KeepErrorMessage {
				return nil
			}
			return json.Unmarshal(m.Next["errorMessage"], &out.ErrorMessage)
		}())
	case settlement.PaymentIdentityType:
		return settlement.IdentifyPayment{PaymentID: m.PaymentID, Mode: m.GatewayMode, Account: m.GatewayAccount}, nil
	case settlement.OrderPaidType:
		return settlement.PayOrder{OrderID: m.OrderID, PlacedAt: m.PlacedAt}, nil
	case settlement.OrderPurgeType:
		return settlement.PurgeOrder{OrderID: m.OrderID}, nil
	case settlement.InvoicePaymentRecordType:
		row := struct {
			settlement.InvoicePayment
			StripeAccountID, StripeSubscriptionID string
		}{}
		err := json.Unmarshal(m.Row, &row)
		row.AccountID, row.SubscriptionID = row.StripeAccountID, row.StripeSubscriptionID
		return settlement.RecordInvoicePayment{Row: row.InvoicePayment}, err
	}
	return nil, fmt.Errorf("unknown mutation %q", m.Type)
}
