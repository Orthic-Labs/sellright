package marketing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Account credit is money the store owes a person, spent with a code. Every change is made by a person who may, and carries a
// key of the page that sent it, so that a repeated click changes nothing twice. Reading needs the same permission: a code can
// be spent by whoever knows it.

const (
	maySpend  = "account_credit"
	noAccount = "credit account not found"
)

// creditError words what the credit service refused.
func creditError(err error) error {
	var refused *credit.Error
	if errors.As(err, &refused) {
		status := http.StatusConflict
		switch refused.Code {
		case credit.InvalidInput:
			status = http.StatusBadRequest
		case credit.Missing:
			status = http.StatusNotFound
		}
		return coded(status, "account_credit_"+string(refused.Code), "", refused.Message)
	}
	if errors.Is(err, locks.ErrUnstable) {
		return refuse(http.StatusConflict, "credit account is busy, retry shortly")
	}
	return err
}

type account struct {
	id, email, currency    string
	code                   *string
	initial, balance, held int64
	disabled               bool
	created                time.Time
}

func (a *account) fields() []any {
	return []any{&a.id, &a.code, &a.email, &a.currency, &a.initial, &a.balance, &a.held, &a.disabled, &a.created}
}

func (a *account) view() obj {
	return obj{kv("id", a.id), kv("code", a.code), kv("email", a.email), kv("currency", a.currency), kv("initialAmount", a.initial), kv("balance", a.balance), kv("held", a.held),
		kv("available", a.balance-a.held), kv("disabled", a.disabled), kv("createdAt", jsval.ISO(a.created))}
}

const readAccounts = `select a.id::text, p.code, a.email_normalized, a.currency, a.initial_amount, a.balance, coalesce((select sum(t.amount) from account_credit_transaction t where t.store_id = $1
	and t.account_credit_id = a.id and t.kind = 'RESERVE' and t.status = 'PENDING'), 0)::bigint, a.disabled, a.created_at from account_credit a join promotion p on p.id = a.promotion_id where a.store_id = $1`

func accountOf(ctx context.Context, tx *tenancy.Tx, id string) (a account, err error) {
	err = found(tx.QueryRow(ctx, readAccounts+" and a.id = $2", tx.StoreID(), id).Scan(a.fields()...), noAccount)
	return a, err
}

// Credits is GET /v1/admin/account-credit, by part of an address or by the whole code.
func (s *Service) Credits() adminreq.Handler {
	in := adminreq.Input{Query: reqin.Shape(field("q", reqin.Optional(reqin.String(reqin.Trim(), reqin.Max(200))))), May: []adminreq.May{adminreq.Permitted(maySpend)}}
	return s.desk.Route(in, func(c *call) error {
		q := jsnum.Lower(c.Query.Text("q"))
		var rows []account
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, (*account).fields, readAccounts+" and ($2 = '' or a.email_normalized like $3 or lower(p.code) = $2) order by a.created_at desc, a.id desc limit 100",
				tx.StoreID(), q, "%"+escapeLike(q)+"%")
			return err
		}); err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i := range rows {
			items[i] = rows[i].view()
		}
		return c.OK(obj{kv("items", items)})
	})
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

func creditID() reqin.Type { return reqin.String(reqin.Pattern(idShape)) }

// CreditDetail is GET /v1/admin/account-credit/{id}: the ledger, and the lines of the orders that spent the credit with the
// cents each unit was paid with, which is what a manual restore needs.
func (s *Service) CreditDetail() adminreq.Handler {
	type entry struct {
		ID           string  `json:"id"`
		Kind         string  `json:"kind"`
		Status       string  `json:"status"`
		Amount       int64   `json:"amount"`
		Delta        int64   `json:"delta"`
		BalanceAfter *int64  `json:"balanceAfter"`
		Reason       *string `json:"reason"`
		Actor        *string `json:"actor"`
		OrderCode    *string `json:"orderCode"`
		CreatedAt    string  `json:"createdAt"`
		created      time.Time
		order        *string
		allocation   json.RawMessage
	}
	type line struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Quantity int64  `json:"quantity"`
		Units    any    `json:"unitCreditCents"`
	}
	in := adminreq.Input{Param: "id", ID: creditID(), May: []adminreq.May{adminreq.Permitted(maySpend)}}
	return s.desk.Route(in, func(c *call) error {
		var a account
		var ledger []entry
		orders := []obj{}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if a, err = accountOf(ctx, tx, c.ID); err != nil {
				return err
			}
			if ledger, err = adminreq.Scan(ctx, tx, func(e *entry) []any {
				return []any{&e.ID, &e.Kind, &e.Status, &e.Amount, &e.Delta, &e.BalanceAfter, &e.Reason, &e.Actor, &e.OrderCode, &e.created, &e.order, &e.allocation}
			}, `select id::text, kind, status, amount, delta, balance_after, reason, actor, order_code, created_at, order_id::text, operational_allocation from account_credit_transaction
				where store_id = $1 and account_credit_id = $2 order by created_at desc, id desc limit 200`, tx.StoreID(), c.ID); err != nil {
				return err
			}
			for i := range ledger {
				e := &ledger[i]
				e.CreatedAt = jsval.ISO(e.created)
				if e.Kind != string(credit.KindRedeem) || e.Status != string(credit.StatusPosted) || e.order == nil {
					continue
				}
				var units any
				if len(e.allocation) > 0 {
					if units, err = reqin.Decode(e.allocation); err != nil {
						return err
					}
				}
				lines, err := adminreq.Scan(ctx, tx, func(l *line) []any { return []any{&l.ID, &l.Name, &l.Quantity} },
					"select id::text, variant_name, (quantity - edit_removed_qty)::int from order_line where store_id = $1 and order_id = $2 order by id", tx.StoreID(), *e.order)
				if err != nil {
					return err
				}
				for j := range lines {
					if lines[j].Units = adminreq.At(units, lines[j].ID); lines[j].Units == nil {
						lines[j].Units = []any{}
					}
				}
				orders = append(orders, obj{kv("orderId", *e.order), kv("orderCode", e.OrderCode), kv("lines", lines)})
			}
			return nil
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("account", a.view()), kv("redeemedOrders", orders), kv("ledger", ledger)})
	})
}

func spending(param string, body reqin.Type) adminreq.Input {
	in := adminreq.Input{Param: param, Body: body, May: []adminreq.May{adminreq.Write, adminreq.Human, adminreq.Permitted(maySpend)}}
	if param != "" {
		in.ID = creditID()
	}
	return in
}

func centsType(low int64) reqin.Type {
	return reqin.Int(reqin.AtLeast(low), reqin.AtMost(credit.MaxCents))
}
func keyField(name string) reqin.Field { return field(name, adminreq.Trimmed(8, 120)) }
func reasonField() reqin.Field         { return field("reason", adminreq.Trimmed(3, 255)) }

// IssueCredit is POST /v1/admin/account-credit/issue.
func (s *Service) IssueCredit() adminreq.Handler {
	body := reqin.Shape(field("email", adminreq.Trimmed(3, 320)), field("amountCents", centsType(1)), keyField("issuanceKey"), field("code", reqin.Optional(adminreq.Trimmed(3, 200))), reasonField())
	return s.desk.Route(spending("", body), func(c *call) error {
		b := c.Body
		var a account
		var created bool
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			out, err := s.Credit.Issue(ctx, tx, credit.IssueRequest{Email: b.Text("email"), Amount: b.Int("amountCents"), IssuanceKey: b.Text("issuanceKey"), Code: b.Ptr("code")})
			if err != nil {
				return err
			}
			if created = out.Created; created {
				if err := c.Audit(ctx, tx, "account_credit", out.Account.ID, "account_credit_issue", obj{kv("email", out.Account.EmailNormalized), kv("amountCents", b.Int("amountCents")), kv("code", out.Code),
					kv("issuanceKey", b.Text("issuanceKey")), kv("reason", b.Text("reason"))}); err != nil {
					return err
				}
			}
			a, err = accountOf(ctx, tx, out.Account.ID)
			return err
		}); err != nil {
			return creditError(err)
		}
		return c.OK(obj{kv("created", created), kv("account", a.view())})
	})
}

var creditEmail = regexp.MustCompile(`^[^` + jsval.SpaceClass + `@]+@[^` + jsval.SpaceClass + `@]+\.[^` + jsval.SpaceClass + `@]+$`)

// normalEmail returns the address as credit is bound to it; ok is false when credit cannot be bound to it.
func normalEmail(email string) (string, bool) {
	n := jsnum.Lower(jsnum.Trim(email))
	if jsnum.Len(n) > 320 || !creditEmail.MatchString(n) {
		return email, false
	}
	return n, true
}

// IssueCredits is POST /v1/admin/account-credit/issue-batch. The first call only checks the rows and returns their digest; the
// second one must bring it, so that what was seen is what is issued. All rows are issued or none.
func (s *Service) IssueCredits() adminreq.Handler {
	row := reqin.Shape(field("email", adminreq.Trimmed(3, 320)), field("amountCents", centsType(1)))
	body := reqin.Shape(field("batch", reqin.String(reqin.Pattern(`^[0-9A-Za-z_-]{1,60}$`))), field("rows", reqin.Array(row, reqin.Min(1), reqin.Max(500))), field("apply", reqin.Default(reqin.Bool(), false)),
		field("digest", reqin.Optional(reqin.String(reqin.Exactly(64)))), reasonField())
	type wanted struct {
		Row    int    `json:"row"`
		Email  string `json:"email"`
		Amount int64  `json:"amountCents"`
	}
	type issued struct {
		wanted
		AccountID string `json:"accountId"`
		Code      string `json:"code"`
		Created   bool   `json:"created"`
	}
	return s.desk.Route(spending("", body), func(c *call) error {
		wrong, rows, seen, total := []string{}, []wanted{}, map[string]bool{}, int64(0)
		for i, v := range c.Body.List("rows") {
			o, _ := v.(*reqin.Object)
			email, ok := normalEmail(o.Text("email"))
			if !ok {
				wrong = append(wrong, fmt.Sprintf("Row %d: invalid email", i+1))
			}
			if seen[email] {
				wrong = append(wrong, fmt.Sprintf("Row %d: duplicate email", i+1))
			}
			seen[email] = true
			rows = append(rows, wanted{i + 1, email, o.Int("amountCents")})
			total += o.Int("amountCents")
		}
		text, err := adminreq.Encoded(rows)
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(text))
		digest, batch := hex.EncodeToString(sum[:]), c.Body.Text("batch")
		answer := func(applied bool, list []issued) error {
			return c.OK(obj{kv("count", len(rows)), kv("totalCents", total), kv("digest", digest), kv("errors", wrong), kv("applied", applied), kv("issued", list)})
		}
		if !c.Body.Flag("apply") || len(wrong) > 0 {
			return answer(false, []issued{})
		}
		if c.Body.Text("digest") != digest {
			return refuse(http.StatusBadRequest, "digest does not match the previewed rows")
		}
		var out []issued
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			type prior struct {
				key, email string
				amount     int64
			}
			before, err := adminreq.Scan(ctx, tx, func(p *prior) []any { return []any{&p.key, &p.email, &p.amount} },
				"select issuance_key, email_normalized, initial_amount from account_credit where store_id = $1 and issuance_key like $2", tx.StoreID(), escapeLike(batch+":")+"%")
			if err != nil {
				return err
			}
			key := func(n int) string { return fmt.Sprintf("%s:%s:%d", batch, digest, n) }
			expected := map[string]wanted{}
			for _, r := range rows {
				expected[key(r.Row)] = r
			}
			for _, p := range before {
				if r, ok := expected[p.key]; !ok || r.Email != p.email || r.Amount != p.amount {
					return refuse(http.StatusConflict, "Batch key already belongs to different input; no credits issued")
				}
			}
			for _, r := range rows {
				i, err := s.Credit.Issue(ctx, tx, credit.IssueRequest{Email: r.Email, Amount: r.Amount, IssuanceKey: key(r.Row)})
				if err != nil {
					return err
				}
				if i.Created {
					if err := c.Audit(ctx, tx, "account_credit", i.Account.ID, "account_credit_issue", obj{kv("email", r.Email), kv("amountCents", r.Amount), kv("code", i.Code), kv("batch", batch),
						kv("row", r.Row), kv("reason", c.Body.Text("reason"))}); err != nil {
						return err
					}
				}
				out = append(out, issued{r, i.Account.ID, i.Code, i.Created})
			}
			return nil
		}); err != nil {
			return creditError(err)
		}
		return answer(true, out)
	})
}

// operate runs one change of an account under its key, and records it unless the key was used before.
func (s *Service) operate(ctx context.Context, tx *tenancy.Tx, c *call, prefix, action string, work func(before account) (func(after account) obj, error)) (after account, err error) {
	before, err := accountOf(ctx, tx, c.ID)
	if err != nil {
		return after, err
	}
	repeated, err := adminreq.Exists(ctx, tx, "select 1 from account_credit_transaction where store_id = $1 and idempotency_key = $2 limit 1", tx.StoreID(), prefix+c.Body.Text("operationKey"))
	if err != nil {
		return after, err
	}
	data, err := work(before)
	if err != nil {
		return after, err
	}
	if after, err = accountOf(ctx, tx, c.ID); err != nil || repeated {
		return after, err
	}
	return after, c.Audit(ctx, tx, "account_credit", c.ID, action, append(data(after), kv("operationKey", c.Body.Text("operationKey")), kv("reason", c.Body.Text("reason"))))
}

func operator(c *call) credit.Operator {
	return credit.Operator{Key: c.Body.Text("operationKey"), Actor: c.Admin.Email, Reason: c.Body.Text("reason")}
}

// AdjustCredit is POST /v1/admin/account-credit/{id}/adjust.
func (s *Service) AdjustCredit() adminreq.Handler {
	body := reqin.Shape(field("deltaCents", nonZero(credit.MaxCents)), keyField("operationKey"), reasonField())
	return s.desk.Route(spending("id", body), func(c *call) error {
		delta := c.Body.Int("deltaCents")
		var a account
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			a, err = s.operate(ctx, tx, c, "adjust:", "account_credit_adjust", func(before account) (func(account) obj, error) {
				_, err := s.Credit.Adjust(ctx, tx, c.ID, delta, operator(c))
				return func(after account) obj {
					return obj{kv("deltaCents", delta), kv("balanceBefore", before.balance), kv("balanceAfter", after.balance)}
				}, err
			})
			return err
		}); err != nil {
			return creditError(err)
		}
		return c.OK(obj{kv("account", a.view())})
	})
}

// SetCreditStatus is POST /v1/admin/account-credit/{id}/status.
func (s *Service) SetCreditStatus() adminreq.Handler {
	return s.desk.Route(spending("id", reqin.Shape(field("disabled", reqin.Bool()), keyField("operationKey"), reasonField())), func(c *call) error {
		off, action := c.Body.Flag("disabled"), "account_credit_enable"
		if off {
			action = "account_credit_disable"
		}
		var a account
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			a, err = s.operate(ctx, tx, c, "status:", action, func(before account) (func(account) obj, error) {
				_, err := s.Credit.SetDisabled(ctx, tx, c.ID, off, operator(c))
				return func(account) obj { return obj{kv("disabledBefore", before.disabled), kv("disabledAfter", off)} }, err
			})
			return err
		}); err != nil {
			return creditError(err)
		}
		return c.OK(obj{kv("account", a.view())})
	})
}

// RestoreCredit is POST /v1/admin/account-credit/{id}/restore: the credit of returned units goes back to the account that paid
// for them.
func (s *Service) RestoreCredit() adminreq.Handler {
	body := reqin.Shape(field("orderCode", adminreq.Trimmed(1, 100)), field("orderLineId", reqin.String(reqin.Pattern(idShape))), field("quantity", reqin.Int(reqin.AtLeast(1), reqin.AtMost(100_000))),
		field("expectedCents", centsType(0)), keyField("operationKey"), reasonField())
	return s.desk.Route(spending("id", body), func(c *call) error {
		b := c.Body
		order, known, err := locks.OrderIDByCode(c.Context(), s.DB, c.Store.StoreID, b.Text("orderCode"))
		if err != nil {
			return err
		}
		if !known {
			return refuse(http.StatusNotFound, "order not found")
		}
		var a account
		var restored int64
		// The order is locked before the account, as everywhere.
		if err := s.Locker.WithLockedSet(c.Context(), c.Store.StoreID, []locks.Subject{locks.OrderSubject{OrderID: order}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) (err error) {
			a, err = s.operate(ctx, tx, c, "manual:", "account_credit_restore", func(before account) (func(account) obj, error) {
				e, err := s.Credit.RestoreManual(ctx, tx, credit.ManualReturn{AccountID: c.ID, OrderID: order, OrderLineID: b.Text("orderLineId"), Quantity: b.Int("quantity"), ExpectedCents: b.Int("expectedCents"),
					Operator: operator(c)})
				if err != nil {
					return nil, err
				}
				restored = e.Amount
				return func(after account) obj {
					return obj{kv("orderCode", b.Text("orderCode")), kv("orderId", order), kv("orderLineId", b.Text("orderLineId")), kv("quantity", b.Int("quantity")), kv("restoredCents", e.Amount),
						kv("balanceBefore", before.balance), kv("balanceAfter", after.balance)}
				}, nil
			})
			return err
		}); err != nil {
			return creditError(err)
		}
		return c.OK(obj{kv("account", a.view()), kv("restoredCents", restored)})
	})
}
