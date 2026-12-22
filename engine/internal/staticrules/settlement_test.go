package staticrules

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnlySettlementWritesMoney(t *testing.T) {
	got, err := CheckSettlement("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range got {
		t.Errorf("%s: [%s] %s", v.File, v.Rule, v.Detail)
	}
}

func checkSource(t *testing.T, path, body string) []Violation {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(path) == ".go" {
		body = "package x\n" + body + "\n"
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := CheckSettlement(root)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Each source breaks the rule one way. One that is no longer caught is a hole in the rule.
func TestSettlementRuleCatches(t *testing.T) {
	const call = "func f(tx T, s string) { tx.Exec(ctx, "
	for name, src := range map[string]string{
		"insert":                   call + "`INSERT INTO payment (id) VALUES ($1)`) }",
		"update":                   call + "`UPDATE payment SET amount = 0`) }",
		"delete":                   call + "`DELETE FROM payment WHERE id = $1`) }",
		"invoice money":            call + "`INSERT INTO subscription_invoice_payment (id) VALUES ($1)`) }",
		"operation row":            call + "`DELETE FROM settlement_operation`) }",
		"effect row":               call + "`UPDATE order_pending_effect SET status = 'done'`) }",
		"merge":                    call + "`MERGE INTO payment USING x ON true WHEN MATCHED THEN DELETE`) }",
		"copy":                     call + "`COPY payment FROM STDIN`) }",
		"truncate":                 call + "`TRUNCATE payment`) }",
		"truncate in a list":       call + "`TRUNCATE TABLE cart, payment CASCADE`) }",
		"drop":                     call + "`DROP TABLE IF EXISTS payment`) }",
		"alter":                    call + "`ALTER TABLE payment DISABLE ROW LEVEL SECURITY`) }",
		"only":                     call + "`UPDATE ONLY payment SET amount = 0`) }",
		"alias":                    call + "`UPDATE payment AS p SET amount = 0`) }",
		"schema and quotes":        call + "`DELETE FROM \"public\".\"payment\"`) }",
		"lower case, new lines":    call + "`update\n\tpayment\n\tset amount = 0`) }",
		"a comment in between":     call + "`UPDATE /* x */ payment -- y\n SET amount = 0`) }",
		"inside a CTE":             call + "`WITH x AS (UPDATE payment SET amount = 0 RETURNING id) SELECT * FROM x`) }",
		"inside a DO block":        call + "`DO $$ BEGIN DELETE FROM payment; END $$`) }",
		"joined literals":          call + "\"UPDATE pay\"+\"ment SET amount = 0\") }",
		"a constant":               "const q = `DELETE FROM payment`",
		"a constant table":         "const table = \"payment\"\n" + call + "\"DELETE FROM \"+table) }",
		"a constant of a constant": "const a = \"pay\"\nconst b = a + \"ment\"\n" + call + "\"DELETE FROM \"+b) }",
		"a local constant":         "func f(tx T) { const table = \"payment\"; tx.Exec(ctx, \"DELETE FROM \"+table) }",
		"a variable statement":     "var q = `DELETE FROM payment`",
		"a method value":           "func f(tx T) { run := tx.Exec; run(ctx, `DELETE FROM payment`) }",
		"a table at run time":      call + "\"DELETE FROM \"+s) }",
		"an update at run time":    call + "\"UPDATE \"+s+\" SET amount = 0\") }",
		"a formatted table":        "func f(s string) string { return fmt.Sprintf(\"INSERT INTO %s (id) VALUES ($1)\", s) }",
		"a loose fragment":         "func f(s string) string { return strings.Join([]string{\"DELETE FROM\", s}, \" \") }",
		"a loose update":           "func f(b B, s string) { b.WriteString(\"UPDATE \"); b.WriteString(s) }",
		"another package's table":  call + "\"DELETE FROM \"+other.Table) }",
		"a clause at run time":     call + "\"UPDATE payment \"+s) }",
		"order Paid":               call + "`UPDATE \"order\" SET state = 'Paid' WHERE id = $1`) }",
		"order state parameter":    call + "`UPDATE \"order\" SET updated_at = now(), state = $2 WHERE id = $1`) }",
		"order state expression":   call + "`UPDATE \"order\" o SET state = CASE WHEN true THEN 'Paid' END`) }",
		"order row assignment":     call + "`UPDATE \"order\" SET (state, code) = ('Paid', 'x')`) }",
		"order row, state last":    call + "`UPDATE \"order\" SET (code, state) = ('x', 'Paid')`) }",
		"order columns at runtime": call + "`UPDATE \"order\" SET `+s+` WHERE id = $1`) }",
		"more order columns":       call + "`UPDATE \"order\" SET code = 'x', `+s) }",
		"order insert Paid":        call + "`INSERT INTO \"order\" (id, state) VALUES ($1, 'Paid')`) }",
		"order insert parameter":   call + "`INSERT INTO \"order\" (id, state) VALUES ($1, $2)`) }",
		"order insert, select":     call + "`INSERT INTO \"order\" (id, state) SELECT id, state FROM old`) }",
		"order insert, no columns": call + "`INSERT INTO \"order\" VALUES ($1)`) }",
		"order upsert Paid":        call + "`INSERT INTO \"order\" (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET state = 'Paid'`) }",
		"order delete":             call + "`DELETE FROM \"order\" WHERE id = $1`) }",
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkSource(t, "internal/orders/x.go", src); len(got) == 0 || got[0].Rule != "settlement" {
				t.Fatalf("not caught: %s", src)
			}
		})
	}
	// Inside the settlement package only the two writer files may do it.
	if got := checkSource(t, "internal/settlement/handlers.go", "const q = `DELETE FROM payment`"); len(got) != 1 {
		t.Fatalf("another settlement file: %+v", got)
	}
	if got := checkSource(t, "internal/settlement/effects.go", "const q = `DELETE FROM payment`"); len(got) != 1 {
		t.Fatalf("the effects file writing payments: %+v", got)
	}
	if got := checkSource(t, "internal/settlement/record.go", "func f(s string) string { return \"DELETE FROM \" + s }"); len(got) != 1 {
		t.Fatalf("a run-time table in the writer: %+v", got)
	}
	if got := checkSource(t, "internal/orders/purge.sql", "delete from payment;"); len(got) != 1 {
		t.Fatalf("an embedded SQL file: %+v", got)
	}
}

func TestSettlementRuleAllows(t *testing.T) {
	const call = "func f(tx T, s string) { tx.Exec(ctx, "
	for name, src := range map[string]string{
		"reads":                call + "`SELECT state FROM payment WHERE id = $1 FOR UPDATE`) }",
		"a lock with a hole":   call + "`SELECT 1 FROM \"order\" WHERE id = $1 FOR UPDATE`+s) }",
		"a similar name":       call + "`UPDATE payment_attempt SET status = 'open'`) }",
		"an unpaid state":      call + "`UPDATE \"order\" SET state = 'Cancelled' WHERE state = 'Paid'`) }",
		"another column":       call + "`UPDATE \"order\" SET customer_id = $1 WHERE id = $2 AND state = $3`) }",
		"a new unpaid order":   call + "`INSERT INTO \"order\" (id, state, code) VALUES ($1, 'PendingPayment', $2)`) }",
		"a default state":      call + "`INSERT INTO \"order\" (id, code) VALUES ($1, $2)`) }",
		"prose":                "var e = errors.New(\"cannot update payment details\")",
		"an ordinary upsert":   call + "`INSERT INTO cart (id) VALUES ($1) ON CONFLICT (id) DO UPDATE SET code = $2`) }",
		"a column at run time": call + "`UPDATE stock SET `+s+` = 1`) }",
	} {
		t.Run(name, func(t *testing.T) {
			if got := checkSource(t, "internal/orders/x.go", src); len(got) != 0 {
				t.Fatalf("refused: %+v", got)
			}
		})
	}
	if got := checkSource(t, "internal/settlement/record.go", "const q = `DELETE FROM payment`"); len(got) != 0 {
		t.Fatalf("the writer itself: %+v", got)
	}
}

func TestSupportPackagesStayOutOfProduction(t *testing.T) {
	const seed = "func f(tx T) { tx.Exec(ctx, `INSERT INTO payment (id) VALUES ($1)`) }"
	const use = "import _ \"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest\""
	for path, want := range map[string]int{"internal/payments/paytest/seed.go": 0, "internal/payments/seed.go": 1} {
		if got := checkSource(t, path, seed); len(got) != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	for path, want := range map[string]int{"internal/refunds/refundstest/x.go": 0, "internal/refunds/x_test.go": 0, "internal/refunds/x.go": 1, "cmd/engine/main.go": 1} {
		if got := checkSource(t, path, use); len(got) != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}
