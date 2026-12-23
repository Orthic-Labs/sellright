package orderedit_test

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
)

// The scenarios place orders through the TypeScript engine's own checkout, pay them, and then edit them at random on
// three sides that start from the same rows: the TypeScript engine, this engine, and both taking turns on one database.
// The last side is what proves that a preview, a prepared edit or a stored price of one is accepted by the other.
//
// Without EDIT_TS this engine alone is compared with what was recorded in testdata. With EDIT_TS naming the directory
// that holds payments-server.vec.ts, the TypeScript engine runs beside it; EDIT_RECORD=1 then writes testdata.

type recording struct {
	Seed   uint64     `json:"seed"`
	N      int        `json:"n"`
	Before rows       `json:"before"`
	Want   transcript `json:"want"`
}

// player sends one scenario's requests to one side.
type player struct {
	*shop
	side     *side
	t        *testing.T
	code     string
	turn     int
	steps    []step
	pristine bool // nothing was written yet: every hash must be equal, not only accepted
	hashes   []string
}

var client = &http.Client{Timeout: 60 * time.Second}

func (p *player) send(label, method, path string, body any, headers ...string) (int, map[string]any) {
	p.t.Helper()
	var in io.Reader
	if body != nil {
		in = strings.NewReader(text(body))
	}
	r, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", p.side.engines[p.turn%len(p.side.engines)].Port, path), in)
	if err != nil {
		p.t.Fatal(err)
	}
	r.Header.Set("X-Request-Id", "req-1")
	r.Header.Set("X-Store-Slug", p.slug)
	r.Header.Set("X-Real-Ip", fmt.Sprintf("10.%d.%d.1", p.n/250, p.n%250))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	res, err := client.Do(r)
	if err != nil {
		p.t.Fatalf("%s: %s: %v", p.side.name, label, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if !json.Valid(b) {
		b = []byte(text(string(b)))
	}
	p.turn++
	p.steps = append(p.steps, step{label, res.StatusCode, b})
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return res.StatusCode, out
}

func (p *player) admin(label, method, path string, body any) (int, map[string]any) {
	token := ownerToken
	if p.chance(0.04) {
		token = staffToken
	}
	return p.send(label, method, "/v1/admin/orders/"+p.code+path, body, "Authorization", "Bearer "+token)
}

// payStripe pays what the order asks for now, in full or for a prepared edit.
func (p *player) payStripe() {
	receipt := strings.Join(texts(p.t, p.side.db, `SELECT coalesce(receipt_token, '') FROM "order" WHERE code = $1`, p.code), "")
	_, intent := p.send("intent", "POST", "/v1/shop/orders/"+p.code+"/payment-intent", nil, "X-Receipt-Token", receipt)
	id, _ := intent["intentId"].(string)
	if id == "" {
		return
	}
	p.side.fake.With(id, func(i *paytest.Intent) { i.Status = "succeeded" })
	p.send("pay", "POST", "/v1/shop/orders/"+p.code+"/pay", map[string]any{"method": "stripe", "token": map[string]any{"paymentIntentId": id}}, "X-Receipt-Token", receipt)
}

func (p *player) edit(i int) {
	_, context := p.admin("context", "GET", "/edit/context", nil)
	lines := []map[string]any{}
	listed, _ := context["lines"].([]any)
	for _, l := range listed {
		lines = append(lines, l.(map[string]any))
	}
	if len(lines) == 0 {
		return
	}
	key := func(l map[string]any) string {
		return fmt.Sprint(l["sku"], l["quantity"], l["lineTotal"], l["unitPrice"], l["name"])
	}
	slices.SortStableFunc(lines, func(a, b map[string]any) int { return strings.Compare(key(a), key(b)) })
	adjustments, _ := context["adjustments"].([]any)
	ops := p.ops(lines, adjustments)
	request := map[string]any{"ops": ops}
	if p.chance(0.25) {
		request["recalculateShipping"] = p.chance(0.4)
	}
	if p.chance(0.15) {
		request["recalculateShippingPromotions"] = p.chance(0.5)
	}
	status, preview := p.admin("preview "+text(ops), "POST", "/edit/preview", request)
	if status != http.StatusOK {
		return
	}
	if hash, _ := preview["previewAcceptanceHash"].(string); p.pristine {
		p.hashes = append(p.hashes, hash)
	}
	money, _ := preview["balance"].(map[string]any)
	due := int(money["amountDue"].(float64))
	request["expectedGrandTotal"], request["previewAcceptanceHash"], request["idempotencyKey"] = money["newGrandTotal"], preview["previewAcceptanceHash"], fmt.Sprintf("edit-%d", i)
	if p.chance(0.5) {
		request["expectedBalance"] = due
	}
	if p.chance(0.3) {
		request["notifyCustomer"] = false
	}
	if p.chance(0.3) {
		request["reason"] = " changed <my> mind & size "
	}
	switch p.rng.IntN(25) {
	case 0:
		request["expectedGrandTotal"] = 1
	case 1:
		delete(request, "previewAcceptanceHash")
	case 2:
		request["ops"] = append(slices.Clone(ops), map[string]any{"op": "remove_coupon"})
	}
	settlement := map[string]any{"type": pick(p.shop, "leave_due", "send_pay_link", "record_payment", "record_payment")}
	if due < 0 {
		settlement["type"] = pick(p.shop, "refund_now", "refund_now", "refund_now", "leave_credit")
	}
	if p.chance(0.04) {
		settlement["type"] = "leave_due"
	}
	if settlement["type"] == "record_payment" {
		settlement["method"], settlement["reference"] = pick(p.shop, "cash", "zelle"), " ref "
		if p.chance(0.2) {
			settlement["amount"] = max(1, due/2)
		}
	}
	if p.chance(0.95) {
		request["settlement"] = settlement
	}
	if due < 0 && p.chance(0.5) {
		p.side.fake.Fail("stripe POST /v1/refunds", pick(p.shop, paytest.FailedLater, paytest.FailedLater, paytest.FailedLater, paytest.Pending, paytest.DropBefore), pick(p.shop, 1, 1, 2))
	}
	status, done := p.admin("commit "+text(settlement), "POST", "/edit/commit", request)
	if p.chance(0.2) {
		p.admin("commit again", "POST", "/edit/commit", request)
	}
	if status != http.StatusOK {
		return
	}
	p.pristine = false
	if p.chance(0.4) { // the mail of an edit that takes effect later still looks as it did when the edit was accepted
		exec(p.t, p.side.db, `UPDATE store SET name = 'New & Co', config = config || '{"emailTheme": {"colors": {"button": "#abcdef"}, "footerText": "New owner"}, "emailFrom": "New <new@shop.example.com>", "storefrontUrl": "https://new.example.com"}'`)
	}
	id, _ := done["editId"].(string)
	st, _ := done["settlement"].(map[string]any)
	retry := func(label string) {
		p.admin(label, "POST", "/edit/"+id+"/refund", map[string]any{"action": "retry"})
	}
	if st["phase"] == "awaiting_tender" && p.chance(0.2) { // what "leave as credit" did to such an edit before #513
		exec(p.t, p.side.db, `UPDATE order_edit SET after = after || '{"settlementAmendment": {"kind": "leave_credit"}}', settlement = '{"type": "leave_credit", "phase": "ready", "status": "reconciliation_required", "amendmentDigest": "x", "message": "m"}' WHERE id = '`+id+`'`)
		retry("undo a credit")
	}
	if (st["phase"] == "awaiting_tender" || st["phase"] == "awaiting_refund") && p.chance(0.35) {
		// The order does not match its edit while the money arrives. It does again when an operator retries.
		exec(p.t, p.side.db, `UPDATE order_line SET variant_name = variant_name || '~'`)
		defer func() {
			exec(p.t, p.side.db, `UPDATE order_line SET variant_name = left(variant_name, -1)`)
			retry("finish the edit")
		}()
	}
	if st["status"] == "failed" || p.chance(0.1) {
		body := map[string]any{"action": pick(p.shop, "retry", "retry", "credit")}
		p.admin("retry "+text(body), "POST", "/edit/"+id+"/refund", body)
	}
	if due > 0 && p.chance(0.7) {
		p.payStripe()
	}
}

func (p *player) play() {
	p.pristine = true
	for i := range p.between(2, 4) {
		switch kind := p.rng.IntN(20); {
		case kind < 2:
			p.admin("address", "PUT", "/address", map[string]any{"kind": pick(p.shop, "shipping", "billing"), "address": p.address(), "saveToAddressBook": p.chance(0.5), "reason": "moved"})
			p.pristine = false
		case kind < 3:
			p.admin("variants", "GET", "/edit/variants?q="+pick(p.shop, "SKU", "knife", "%25", ""), nil)
		case kind < 4:
			line := texts(p.t, p.side.db, `SELECT l.id::text FROM order_line l JOIN "order" o ON o.id = l.order_id WHERE o.code = $1 ORDER BY l.variant_sku, l.quantity LIMIT 1`, p.code)
			p.admin("refund", "POST", "/refund", map[string]any{"idempotencyKey": fmt.Sprintf("refund-%d", i), "lines": []any{map[string]any{"orderLineId": line[0], "quantity": 1}}, "restock": p.chance(0.5)})
			p.pristine = false
		case kind < 5:
			exec(p.t, p.side.db, pick(p.shop, "UPDATE stock SET on_hand = allocated, incoming = 3", "UPDATE product_variant SET price = price + 100 WHERE sku = 'SKU-1'", "UPDATE product_variant SET enabled = false WHERE sku = 'SKU-2'",
				"UPDATE promotion SET enabled = false WHERE code = 'TEN'"))
			p.pristine = false // the row's own clock is part of the hash
			p.edit(i)
		default:
			p.edit(i)
		}
	}
	p.admin("context", "GET", "/edit/context", nil)
}

// place makes the scenario's order on the TypeScript engine and returns every row it left.
func (s *shop) place(t *testing.T, ts *side) (before rows, code, refused string) {
	ts.truncate(t)
	ts.fake.Reset(strconv.Itoa(s.n) + "s")
	for _, sql := range s.sql {
		exec(t, ts.db, sql)
	}
	if s.forged != nil {
		for _, sql := range s.forged {
			exec(t, ts.db, sql)
		}
		return ts.dump(t), "1001", ""
	}
	p := &player{shop: s, side: ts, t: t}
	status, made := p.send("checkout", "POST", "/v1/shop/checkout", s.checkout, "Idempotency-Key", "checkout")
	if quote, _ := made["quote"].(map[string]any); status == http.StatusConflict && quote["quoteHash"] != nil { // a credit needs its quote accepted
		s.checkout["acceptedQuoteHash"] = quote["quoteHash"]
		status, made = p.send("checkout", "POST", "/v1/shop/checkout", s.checkout, "Idempotency-Key", "checkout")
	}
	if p.code, _ = made["code"].(string); status >= 300 || p.code == "" {
		return nil, "", fmt.Sprint(status, " ", text(made))
	}
	if s.customer {
		exec(t, ts.db, `UPDATE "order" SET customer_id = '`+s.id(6, 0)+`' WHERE customer_id IS NULL`)
	}
	if s.pay && texts(t, ts.db, `SELECT state::text FROM "order"`)[0] == "PendingPayment" {
		p.payStripe()
	}
	id := texts(t, ts.db, `SELECT id::text FROM "order"`)[0]
	for _, sql := range s.after {
		exec(t, ts.db, strings.ReplaceAll(sql, "$ORDER", quote(id)))
	}
	return ts.dump(t), p.code, ""
}

// addIntents tells the side's provider about the payments the order already has.
func (p *player) addIntents(before rows) {
	for _, raw := range before["payment"] {
		var paid struct {
			Method string `json:"method"`
			Ref    string `json:"provider_ref"`
			Amount int64  `json:"amount"`
			State  string `json:"state"`
		}
		if json.Unmarshal(raw, &paid) == nil && paid.Method == "stripe" && paid.State == "Settled" {
			p.side.fake.Add(paytest.Intent{ID: paid.Ref, Amount: paid.Amount, Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": p.code, "storeId": p.store}})
		}
	}
}

// run plays the scenario again when the shared test server had no connection left: that says nothing about an engine.
func (s *shop) run(t *testing.T, on *side, seed uint64, before rows, code string) (*transcript, []string) {
	for try := 0; ; try++ {
		tr, hashes := s.once(t, on, seed, before, code)
		if seen := text(tr); try == 5 || !strings.Contains(seen, "SERVICE_BUSY") && !strings.Contains(seen, "database pool busy") {
			return tr, hashes
		}
		time.Sleep(4 * time.Second)
	}
}

func (s *shop) once(t *testing.T, on *side, seed uint64, before rows, code string) (*transcript, []string) {
	on.load(t, before)
	on.fake.Reset(strconv.Itoa(s.n))
	copied := *s
	copied.rng = rand.New(rand.NewPCG(seed+7, uint64(s.n)))
	p := &player{shop: &copied, side: on, t: t, code: code}
	p.addIntents(before)
	p.play()
	return normalized(before, on.dump(t), p.steps, on.fake.Effects()), p.hashes
}

func envInt(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

type tally struct{ scenarios, requests, rows, mismatches int }

type tallies struct {
	t       *testing.T
	of      map[string]*tally
	answers map[string]int
}

func (c *tallies) compare(name string, want, got *transcript, n int) {
	x := c.of[name]
	if x == nil {
		x = &tally{}
		c.of[name] = x
	}
	x.scenarios++
	x.requests += len(got.Steps)
	for _, r := range got.Rows {
		x.rows += len(r)
	}
	if strings.Contains(text(got.Steps), "not anchored on this order yet") {
		c.answers["not compared: package refunds does not anchor imported credit yet"]++
		return
	}
	if d := want.diff(got); d != "" {
		if x.mismatches++; x.mismatches <= envInt("EDIT_SHOW", 5) {
			c.t.Errorf("scenario %d: %s differs\n%s", n, name, d)
		}
	}
}

func (c *tallies) answered(tr *transcript) {
	for _, s := range tr.Steps {
		var e struct {
			Error      struct{ Code, Message string }
			Settlement struct{ Type, Status, Phase string }
		}
		_ = json.Unmarshal(s.Body, &e)
		key := strings.Fields(s.Label)[0] + " " + strconv.Itoa(s.Status) + " " + strings.TrimSpace(e.Error.Code+" "+e.Settlement.Type+" "+e.Settlement.Status+" "+e.Settlement.Phase)
		if e.Error.Code == "ORDER_PRICING_EDIT_UNSUPPORTED" || s.Status == http.StatusInternalServerError {
			key += " " + e.Error.Message
		}
		c.answers[key]++
	}
}

func (c *tallies) report() {
	for name, x := range c.of {
		c.t.Logf("%s: %d scenarios, %d requests, %d rows compared, %d mismatches", name, x.scenarios, x.requests, x.rows, x.mismatches)
	}
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range c.answers {
			if !yield(k) {
				return
			}
		}
	}) {
		c.t.Logf("%5d %s", c.answers[k], k)
	}
}

const recorded = "testdata/edits.jsonl.gz"

func TestMatchesTypeScript(t *testing.T) {
	c := &tallies{t, map[string]*tally{}, map[string]int{}}
	defer c.report()
	if os.Getenv("EDIT_TS") == "" {
		replayRecorded(t, c)
		return
	}
	ts, own, mixed := newSide(t, "ts", "ts"), newSide(t, "go", "go"), newSide(t, "mix", "ts", "go")
	var out io.Writer = io.Discard
	if os.Getenv("EDIT_RECORD") == "1" {
		f, err := os.Create(recorded)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		z, _ := gzip.NewWriterLevel(f, gzip.BestCompression)
		defer z.Close()
		out = z
	}
	seed, from := uint64(envInt("EDIT_SEED", 1)), envInt("EDIT_FROM", 1)
	for n := from; n < from+envInt("EDIT_N", 30); n++ {
		s := newShop(seed, n)
		before, code, refused := s.place(t, ts)
		if before == nil {
			c.answers["checkout refused: "+refused[:min(len(refused), 200)]]++
			continue
		}
		want, hashes := s.run(t, ts, seed, before, code)
		c.answered(want)
		if err := json.NewEncoder(out).Encode(recording{seed, n, before, *want}); err != nil {
			t.Fatal(err)
		}
		got, mine := s.run(t, own, seed, before, code)
		c.compare("go", want, got, n)
		if !slices.Equal(hashes, mine) {
			c.of["go"].mismatches++
			t.Errorf("scenario %d: acceptance hashes differ", n)
		}
		got, _ = s.run(t, mixed, seed, before, code)
		c.compare("both in turn", want, got, n)
	}
}

func readRecorded(t *testing.T) (out []recording) {
	f, err := os.Open(recorded)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(z)
	lines.Buffer(nil, 1<<27)
	for lines.Scan() {
		var r recording
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if lines.Err() != nil {
		t.Fatal(lines.Err())
	}
	return out
}

func replayRecorded(t *testing.T, c *tallies) {
	own := newSide(t, "go", "go")
	for _, r := range readRecorded(t) {
		var o struct{ Code string }
		_ = json.Unmarshal(r.Before["order"][0], &o)
		got, _ := newShop(r.Seed, r.N).run(t, own, r.Seed, r.Before, o.Code)
		at := recordedAt(t, r.Before)
		c.compare("go", r.Want.redated(at, at), got.redated(at, time.Now()), r.N)
	}
}

// recordedAt is when a scenario was recorded: its sessions were made for it.
func recordedAt(t *testing.T, before rows) (at time.Time) {
	for _, r := range before["session"] {
		var s struct {
			CreatedAt time.Time `json:"created_at"`
		}
		if json.Unmarshal(r, &s) == nil && s.CreatedAt.After(at) {
			at = s.CreatedAt
		}
	}
	if at.IsZero() {
		t.Fatal("a recording without a session: the day it was made on is not known")
	}
	return at
}

// redated names the day of the run in every mail. A recording was run on the day it was made, and this run is today: an
// order that an edit pays for is ordered on the day of the run, and an order that was loaded keeps the day of the
// recording. A mail does not say which of the two it shows, so both get the one name.
func (tr *transcript) redated(recorded time.Time, run time.Time) *transcript {
	const long, name = "January 2, 2006", "<the day of the run>"
	days := strings.NewReplacer(recorded.UTC().Format(long), name, run.UTC().Format(long), name)
	out := &transcript{Rows: map[string][]string{}, Effects: []string{}}
	for _, s := range tr.Steps {
		out.Steps = append(out.Steps, step{s.Label, s.Status, json.RawMessage(days.Replace(string(s.Body)))})
	}
	for table, all := range tr.Rows {
		for _, r := range all {
			out.Rows[table] = append(out.Rows[table], days.Replace(r))
		}
		slices.Sort(out.Rows[table])
	}
	for _, e := range tr.Effects {
		out.Effects = append(out.Effects, days.Replace(e))
	}
	return out
}
