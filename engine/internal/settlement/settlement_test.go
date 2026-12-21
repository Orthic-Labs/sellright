package settlement_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement/settletest"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The tables below must know every member of their set: a member added without a decision fails here.
func TestClosedSets(t *testing.T) {
	kinds, mutations := map[settlement.EffectKind]bool{}, map[settlement.MutationType]bool{}
	for _, k := range settlement.Kinds() {
		p, err := settlement.PolicyOf(k)
		if err != nil || p.Identity == "" {
			t.Errorf("%s: %+v, %v", k, p, err)
		}
		if p.Monotone && len(p.Effects) > 0 {
			t.Errorf("%s has no operation row to hang effects on", k)
		}
		for _, e := range p.Effects {
			kinds[e] = true
		}
		for _, m := range p.Mutations {
			mutations[m] = true
		}
	}
	for _, k := range settlement.EffectKinds() {
		if !kinds[k] {
			t.Errorf("no operation can cause %s", k)
		}
	}
	for _, m := range settlement.MutationTypes() {
		if !mutations[m] {
			t.Errorf("no operation can do %s", m)
		}
	}
	for _, m := range []settlement.Mutation{settlement.InsertPayments{}, settlement.AdvancePayment{}, settlement.IdentifyPayment{}, settlement.PayOrder{}, settlement.InsertOrders{}, settlement.RecordInvoicePayment{}, settlement.PurgeOrder{}} {
		delete(mutations, m.Type())
	}
	if len(mutations) > 0 {
		t.Errorf("mutation types without a type: %v", mutations)
	}
	for _, c := range settlement.Classifications() {
		if fx, err := settlement.AuthorizedEffects(c); err != nil || !slices.Contains(fx, settlement.AdminReview) {
			t.Errorf("%s: %v, %v", c, fx, err)
		}
	}
	if _, err := settlement.PolicyOf("made_up"); err == nil {
		t.Error("an unknown kind has a policy")
	}
	if _, err := settlement.AuthorizedEffects("made_up"); err == nil {
		t.Error("an unknown classification authorizes something")
	}
}

type shop struct {
	t            *testing.T
	db           *tenancy.DB
	e            *settletest.Engine
	owner        settletest.Owner
	store, order string
	line         string
}

func newShop(t *testing.T, slug string, change func(*settlement.Deps), policies ...policy.Policy) *shop {
	s := &shop{t: t, db: testdb.Open(t, "8"), owner: owner(t)}
	c := testdb.Owner(t)
	s.store = testdb.Store(t, c, slug, `{"notifications":{"operatorEmail":"ops@example.com"}}`)
	one := func(dst *string, sql string, args ...any) {
		if err := c.QueryRow(t.Context(), sql, args...).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	var product, variant string
	one(&product, "INSERT INTO product (store_id, slug, name, status) VALUES ($1, 'p', 'P', 'active') RETURNING id::text", s.store)
	one(&variant, "INSERT INTO product_variant (store_id, product_id, sku, name, price, fulfillment_type, app_key, license_duration_days) VALUES ($1, $2, 'S', 'V', 1000, 'license', 'app', 30) RETURNING id::text", s.store, product)
	one(&s.order, `INSERT INTO "order" (store_id, code, grand_total, subtotal, metadata) VALUES ($1, 'R-1', 1000, 1000, '{"contact":{"email":"g@example.com"}}') RETURNING id::text`, s.store)
	one(&s.line, "INSERT INTO order_line (store_id, order_id, variant_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name) VALUES ($1, $2, $3, 1, 1000, 1000, 1000, 'S', 'V') RETURNING id::text", s.store, s.order, variant)
	if err := s.owner.Exec("INSERT INTO webhook_endpoint (store_id, url, topics, secret) VALUES ('" + s.store + "', 'https://h.example.com', '{*}', 's')"); err != nil {
		t.Fatal(err)
	}
	s.e = settletest.New(t, s.db, change, policies...)
	return s
}

func (s *shop) count(want int, sql string) {
	s.t.Helper()
	got, err := s.owner.Texts("SELECT count(*)::text FROM "+sql+" AND store_id = $1", s.store)
	if err != nil || got[0] != fmt.Sprint(want) {
		s.t.Errorf("%s: got %v (%v), want %d", sql, got, err, want)
	}
}

func (s *shop) sql(sql string) {
	s.t.Helper()
	if err := s.owner.Exec(strings.NewReplacer("$order", "'"+s.order+"'", "$store", "'"+s.store+"'").Replace(sql)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shop) under(fn func(context.Context, *tenancy.Tx) error) error {
	return s.e.Locker.WithLockedSet(s.t.Context(), s.store, []locks.Subject{locks.OrderSubject{OrderID: s.order}},
		func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error { return fn(ctx, tx) }, locks.MustCommit())
}

func (s *shop) pay(ref string, amount int64, state gateway.State) (out settlement.PaymentApplied, err error) {
	err = s.under(func(ctx context.Context, tx *tenancy.Tx) error {
		out, err = s.e.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: s.order, Method: "stripe", Amount: &amount, Result: gateway.PaymentResult{State: state, ProviderRef: &ref}})
		return err
	})
	return out, err
}

func (s *shop) paidOnce() {
	s.t.Helper()
	s.count(1, "payment WHERE state = 'Settled'")
	s.count(1, "settlement_operation WHERE operation_kind = 'payment_settled'")
	s.count(1, "settlement_operation WHERE operation_kind = 'order_paid_transition'")
	s.count(3, "order_pending_effect WHERE status = 'done'")
	s.count(3, "order_pending_effect WHERE true")
	s.count(1, "license WHERE true")
	s.count(1, "email_outbox WHERE kind = 'order_confirmation'")
	s.count(1, "webhook_delivery WHERE topic = 'order.paid'")
	s.count(1, `"order" WHERE state = 'Paid'`)
}

// The webhook and the browser confirm one payment at the same moment, some of them with an older answer.
func TestWebhookAgainstBrowser(t *testing.T) {
	for round := range 8 {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			s := newShop(t, fmt.Sprintf("race-%d", round), nil, policy.Default())
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Go(func() {
					<-start
					state := gateway.Settled
					if i%4 == 3 {
						state = gateway.Pending
					}
					if _, err := s.pay("pi_race", 1000, state); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			wg.Wait()
			s.paidOnce()
			if len(s.e.Rewarded) != 1 {
				t.Errorf("points were posted %d times", len(s.e.Rewarded))
			}
		})
	}
}

// Without the order lock the operation's own identity still lets one observation through.
func TestConcurrentFirstObservations(t *testing.T) {
	s := newShop(t, "observe", nil, policy.Default())
	ref := "pi_seen"
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, replayed := 0, 0
	for range 8 {
		wg.Go(func() {
			err := s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) error {
				r, err := s.e.Record(ctx, tx, settlement.Operation{Kind: settlement.PaymentSettled, ID: "ignored", Mutations: []settlement.Mutation{settlement.InsertPayments{Rows: []settlement.Payment{
					{OrderID: s.order, Method: "stripe", Amount: 100, State: gateway.Settled, ProviderRef: &ref}}}}})
				mu.Lock()
				defer mu.Unlock()
				if r.Created {
					created++
				}
				if r.Replayed {
					replayed++
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if created != 1 || replayed != 7 {
		t.Errorf("%d created, %d replayed", created, replayed)
	}
	s.count(1, "payment WHERE true")
	s.count(1, "settlement_operation WHERE true")
}

func TestTwoWorkersRunAnEffectOnce(t *testing.T) {
	s := newShop(t, "workers", nil, policy.Default())
	s.sql(`UPDATE "order" SET state = 'Paid' WHERE id = $order`)
	if err := s.under(func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := s.e.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderPaidTransition, ID: s.order, OrderID: s.order, Deferred: true,
			Effects: settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: s.order, PaidAt: time.Now(), Variant: settlement.Settle})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 60 {
				claimed, err := s.e.Claim(t.Context(), s.store, 10)
				if err != nil {
					t.Error(err)
				}
				for _, e := range claimed {
					if out, err := s.e.Process(t.Context(), s.store, e); err != nil || out != settlement.OutcomeDone {
						t.Errorf("%s: %s %v", e.Kind, out, err)
					}
				}
			}
		})
	}
	wg.Wait()
	s.count(3, "order_pending_effect WHERE status = 'done' AND attempts = 1")
	s.count(1, "license WHERE true")
	s.count(1, "email_outbox WHERE true")
}

func TestStaleClaimIsTakenOverAndFenced(t *testing.T) {
	s := newShop(t, "stale", nil, policy.Default())
	s.sql(`UPDATE "order" SET state = 'Paid' WHERE id = $order`)
	s.sql(`INSERT INTO settlement_operation (store_id, operation_kind, operation_id) VALUES ($store, 'order_paid_transition', 'x')`)
	s.sql(`INSERT INTO order_pending_effect (store_id, operation_kind, operation_id, effect_kind, payload) VALUES ($store, 'order_paid_transition', 'x', 'license_issue', jsonb_build_object('orderId', $order, 'paidAt', '2024-01-01T00:00:00.000Z'))`)
	claim := func(want int) (e settlement.Effect) {
		t.Helper()
		got, err := s.e.Claim(t.Context(), s.store, 10)
		if err != nil || len(got) != want {
			t.Fatalf("claimed %d (%v), want %d", len(got), err, want)
		}
		if want > 0 {
			e = got[0]
		}
		return e
	}
	slow := claim(1)
	claim(0)
	s.sql(`UPDATE order_pending_effect SET claimed_at = now() - interval '6 minutes' WHERE store_id = $store`)
	owner := claim(1)
	for _, step := range []struct {
		e    settlement.Effect
		want settlement.Outcome
	}{{slow, settlement.OutcomeStale}, {owner, settlement.OutcomeDone}, {slow, settlement.OutcomeStale}, {owner, settlement.OutcomeStale}} {
		if out, err := s.e.Process(t.Context(), s.store, step.e); err != nil || out != step.want {
			t.Fatalf("got %s (%v), want %s", out, err, step.want)
		}
	}
	s.count(1, "license WHERE true")
	s.count(1, "order_pending_effect WHERE attempts = 2 AND status = 'done'")
}

// Without a loyalty port the points wait, and so does what comes after them; the rest is done and nothing is lost.
func TestUnportedEffectStaysPending(t *testing.T) {
	s := newShop(t, "unported", func(d *settlement.Deps) { d.Rewards = nil }, policy.Default())
	if got := s.e.Unported(); !slices.Equal(got, []settlement.EffectKind{settlement.LoyaltyEarn}) {
		t.Fatalf("unported: %v", got)
	}
	if out, err := s.pay("pi_1", 1000, gateway.Settled); err != nil || out.Order != orderstate.Paid {
		t.Fatalf("%+v %v", out, err)
	}
	if claimed, err := s.e.Claim(t.Context(), s.store, 10); err != nil || len(claimed) > 0 {
		t.Fatalf("a worker claimed %+v (%v)", claimed, err)
	}
	s.count(1, "order_pending_effect WHERE effect_kind = 'license_issue' AND status = 'done'")
	s.count(1, "order_pending_effect WHERE effect_kind = 'loyalty_earn' AND status = 'pending' AND attempts = 0")
	s.count(1, "order_pending_effect WHERE effect_kind = 'notification' AND status = 'pending' AND attempts = 0")
	if n, err := s.e.CountOpen(t.Context()); err != nil || n < 2 {
		t.Fatalf("%d open (%v)", n, err)
	}
	// A build with the port picks them up.
	full := settletest.New(t, s.db, nil, policy.Default())
	for range 2 {
		claimed, err := full.Claim(t.Context(), s.store, 10)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claimed %d (%v)", len(claimed), err)
		}
		if out, err := full.Process(t.Context(), s.store, claimed[0]); err != nil || out != settlement.OutcomeDone {
			t.Fatal(out, err)
		}
	}
	s.paidOnce()
}

// A policy may refuse licences, crash or shape the answer; the captured money is on record either way.
func TestMoneySurvivesPolicies(t *testing.T) {
	refuse := policy.Default()
	refuse.RevalidateForIssuance = func(context.Context, *tenancy.Tx, policy.IssuanceInput) (policy.IssuanceVerdict, error) {
		return policy.IssuanceVerdict{Code: "CREDIT_GONE"}, nil
	}
	crash := policy.Default()
	crash.RevalidateForIssuance = func(context.Context, *tenancy.Tx, policy.IssuanceInput) (policy.IssuanceVerdict, error) {
		panic("bug")
	}
	silent := policy.Default() // answers with neither yes nor a code
	silent.RevalidateForIssuance = func(context.Context, *tenancy.Tx, policy.IssuanceInput) (policy.IssuanceVerdict, error) {
		return policy.IssuanceVerdict{}, nil
	}
	for name, c := range map[string]struct {
		p      policy.Policy
		status string
	}{"refuses": {refuse, "terminal"}, "crashes": {crash, "pending"}, "silent": {silent, "pending"}} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t, "policy-"+name, nil, c.p)
			if out, err := s.pay("pi_1", 1000, gateway.Settled); err != nil || out.Order != orderstate.Paid {
				t.Fatalf("%+v %v", out, err)
			}
			s.count(1, "payment WHERE state = 'Settled'")
			s.count(1, `"order" WHERE state = 'Paid'`)
			s.count(0, "license WHERE true")
			s.count(1, "order_pending_effect WHERE effect_kind = 'license_issue' AND status = '"+c.status+"'")
		})
	}
}

type failingRewards struct {
	settlement.Rewards
	fail func(context.Context, *tenancy.Tx) error
}

func (r failingRewards) PostPaidOrderRewards(ctx context.Context, tx *tenancy.Tx, in settlement.PaidOrderRewards) error {
	if _, err := tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, action) VALUES ($1, 'test', 'probe', 'half_done')", tx.StoreID()); err != nil {
		return err
	}
	return r.fail(ctx, tx)
}

// The real server raises each code inside the effect. An ordinary failure, a panic included, costs only the effect; an
// error that asks for a restart, or a lost connection, takes the transaction with it so the caller can run it again.
func TestFailingEffectNeverCostsThePayment(t *testing.T) {
	raise := func(code string) func(context.Context, *tenancy.Tx) error {
		return func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "DO $$ BEGIN RAISE EXCEPTION 'raised' USING ERRCODE = '"+code+"'; END $$")
			return err
		}
	}
	cases := map[string]struct {
		fail  func(context.Context, *tenancy.Tx) error
		keeps bool
	}{
		"an error": {func(context.Context, *tenancy.Tx) error { return errors.New("points exploded") }, true},
		"a panic":  {func(context.Context, *tenancy.Tx) error { panic("points exploded") }, true},
		"bad SQL":  {raise("22012"), true},
		"conflict": {raise("23505"), true},
		"lost connection": {func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "SELECT pg_terminate_backend(pg_backend_pid())")
			return err
		}, false},
	}
	for _, code := range []string{"40P01", "40001", "55P03", "57014", "57P01", "25P02", "08006"} {
		cases[code] = struct {
			fail  func(context.Context, *tenancy.Tx) error
			keeps bool
		}{raise(code), false}
	}
	n := 0
	for name, c := range cases {
		n++
		t.Run(name, func(t *testing.T) {
			s := newShop(t, fmt.Sprintf("fail-%d", n), func(d *settlement.Deps) { d.Rewards = failingRewards{d.Rewards, c.fail} }, policy.Default())
			ref := "pi_1"
			// One plain transaction: locks.WithLockedSet would restart a deadlock for ever here.
			err := s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := s.e.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: s.order, Method: "stripe", Result: gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref}})
				return err
			})
			s.count(0, "audit_log WHERE action = 'half_done'")
			if !c.keeps {
				if err == nil {
					t.Fatal("the transaction committed")
				}
				s.count(0, "payment WHERE true")
				s.count(0, "settlement_operation WHERE true")
				s.count(1, `"order" WHERE state = 'PendingPayment'`)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s.count(1, "payment WHERE state = 'Settled'")
			s.count(1, `"order" WHERE state = 'Paid'`)
			s.count(1, "order_pending_effect WHERE effect_kind = 'license_issue' AND status = 'done'")
			s.count(1, "order_pending_effect WHERE effect_kind = 'loyalty_earn' AND status = 'pending' AND attempts = 1 AND claim_token IS NULL AND next_attempt_at > now()")
			s.count(1, "order_pending_effect WHERE effect_kind = 'notification' AND status = 'pending' AND attempts = 0")
			s.count(0, "email_outbox WHERE true")
			// Once the cause is gone a worker finishes both, in order.
			s.sql(`UPDATE order_pending_effect SET next_attempt_at = now() WHERE store_id = $store`)
			fixed := settletest.New(t, s.db, nil, policy.Default())
			for range 2 {
				claimed, err := fixed.Claim(t.Context(), s.store, 10)
				if err != nil || len(claimed) != 1 {
					t.Fatalf("claimed %d (%v)", len(claimed), err)
				}
				if out, err := fixed.Process(t.Context(), s.store, claimed[0]); err != nil || out != settlement.OutcomeDone {
					t.Fatal(out, err)
				}
			}
			s.paidOnce()
		})
	}
}

// A person's own action keeps all or nothing: they see the error and can ask again.
func TestRunNowAbortsOnFailure(t *testing.T) {
	s := newShop(t, "run-now", func(d *settlement.Deps) {
		d.Rewards = failingRewards{d.Rewards, func(context.Context, *tenancy.Tx) error { panic("points exploded") }}
	}, policy.Default())
	err := s.under(func(ctx context.Context, tx *tenancy.Tx) error {
		r, err := s.e.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderPaidTransition, ID: s.order, OrderID: s.order, Deferred: true,
			Mutations: []settlement.Mutation{settlement.PayOrder{OrderID: s.order, PlacedAt: time.Now()}},
			Effects:   settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: s.order, PaidAt: time.Now(), Variant: settlement.Settle})})
		if err != nil {
			return err
		}
		return s.e.RunNow(ctx, tx, r.EffectIDs)
	})
	if err == nil || !strings.Contains(err.Error(), "points exploded") {
		t.Fatalf("got %v", err)
	}
	s.count(0, "settlement_operation WHERE true")
}

// In a strict build, effects of a settlement whose caller took no lock set are refused, and the settlement with them.
func TestLockOrderIsEnforcedInline(t *testing.T) {
	s := newShop(t, "lock-order", func(d *settlement.Deps) { d.StrictLockOrder = true }, policy.Default())
	paid := settlement.Operation{Kind: settlement.OrderPaidTransition, ID: s.order, OrderID: s.order, Mutations: []settlement.Mutation{settlement.PayOrder{OrderID: s.order, PlacedAt: time.Now()}},
		Effects: settlement.PaidOrderEffects(settlement.PaidOrder{OrderID: s.order, PaidAt: time.Now(), Variant: settlement.Settle})}
	record := func(ctx context.Context, tx *tenancy.Tx) error { _, err := s.e.Record(ctx, tx, paid); return err }
	if err := s.db.WithStore(t.Context(), s.store, record); err == nil || !strings.Contains(err.Error(), "without a covering lock set") {
		t.Fatalf("got %v", err)
	}
	s.count(0, "settlement_operation WHERE true")
	if err := s.under(record); err != nil { // issuing adds a licence row the set does not name; later effects must cope
		t.Fatal(err)
	}
	s.count(3, "order_pending_effect WHERE status = 'done'")
}

// The approver never waits for an effect a worker holds: it answers busy.
func TestApprovalDuringWork(t *testing.T) {
	s := newShop(t, "busy", nil, policy.Default())
	s.sql(`UPDATE "order" SET state = 'Paid', grand_total = 0 WHERE id = $order`)
	if err := s.under(func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := s.e.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderEditBalanceSettled, ID: "e", OrderID: s.order, Effects: settlement.EditBalanceEffects(s.order, nil, false, settlement.Agent, time.Now())})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.owner.Texts("SELECT id::text FROM order_pending_effect WHERE store_id = $1 AND effect_kind = 'edit_reconcile' AND last_error = 'AGENT_ISSUANCE_REFUSED'", s.store)
	if err != nil || len(ids) != 1 {
		t.Fatal(ids, err)
	}
	by := settlement.Approver{AdminUserID: s.order, Email: "boss@example.com"}
	err = s.db.WithStore(t.Context(), s.store, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM order_pending_effect WHERE id = $1 FOR UPDATE", ids[0]); err != nil {
			return err
		}
		_, err := s.e.ApproveIssuance(ctx, s.store, ids[0], by)
		var refused *settlement.ApprovalError
		if !errors.As(err, &refused) || refused.Code != "EFFECT_BUSY" {
			return fmt.Errorf("got %v, want EFFECT_BUSY", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	approvals := make(chan bool, 4)
	for range 4 {
		wg.Go(func() {
			out, err := s.e.ApproveIssuance(t.Context(), s.store, ids[0], by)
			var refused *settlement.ApprovalError
			if err != nil && !(errors.As(err, &refused) && refused.Code == "EFFECT_BUSY") {
				t.Error(err)
			}
			approvals <- out.ApprovedNow
		})
	}
	wg.Wait()
	close(approvals)
	n := 0
	for now := range approvals {
		if now {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d approvals took effect", n)
	}
	s.count(1, "license WHERE true")
}

// A payload names what it acts on or the effect does not run.
func TestPayloadsAreChecked(t *testing.T) {
	s := newShop(t, "payload", nil, policy.Default())
	s.sql(`INSERT INTO settlement_operation (store_id, operation_kind, operation_id) VALUES ($store, 'order_paid_transition', 'x')`)
	for _, k := range settlement.EffectKinds() {
		if k == settlement.AdminReview {
			continue
		}
		b, _ := json.Marshal(string(k))
		s.sql(`INSERT INTO order_pending_effect (store_id, operation_kind, operation_id, effect_kind, payload) VALUES ($store, 'order_paid_transition', 'x', ` + "'" + strings.Trim(string(b), `"`) + `', '{}')`)
	}
	claimed, err := s.e.Claim(t.Context(), s.store, 10)
	if err != nil || len(claimed) != 1 || claimed[0].Kind != settlement.LicenseIssue {
		t.Fatalf("%+v %v", claimed, err)
	}
	if out, err := s.e.Process(t.Context(), s.store, claimed[0]); err != nil || out != settlement.OutcomeRetry {
		t.Fatal(out, err)
	}
	s.count(1, "order_pending_effect WHERE last_error = 'effect payload names no order' AND status = 'pending'")
}
