package marketing

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type shop struct {
	t     *testing.T
	id    string
	h     http.Handler
	w     *replay.World
	s     *Service
	texts func(sql string) []string
	token string
}

func newShop(t *testing.T, slug, config string) *shop {
	db, c := testdb.Open(t, "8"), testdb.Owner(t)
	x := &shop{t: t, id: testdb.Store(t, c, slug, config), w: replay.NewWorld(t), token: "synthetic-" + slug}
	x.texts = func(sql string) []string {
		out, err := owner(t).Texts(strings.ReplaceAll(sql, "$store", "'"+x.id+"'"))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	x.texts(`with u as (insert into admin_user (email) values ('` + slug + `@example.com') returning id), m as (insert into admin_user_store (admin_user_id, store_id, role) select id, $store, 'owner' from u)
		insert into session (admin_user_id, token_hash, expires_at) select id, encode(sha256('` + x.token + `'), 'hex'), '2099-01-01' from u returning id::text`)
	x.s, x.h, _ = open(t, db, x.w)
	return x
}

func (x *shop) ask(method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+x.token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (x *shop) want(status int, in, method, path, body string) string {
	x.t.Helper()
	got, answer := x.ask(method, path, body)
	if got != status || !strings.Contains(answer, in) {
		x.t.Errorf("%s %s %s: %d %s, want %d with %q", method, path, body, got, answer, status, in)
	}
	return answer
}

// Each of these is the client's error, or nothing to do; none is a failure (#518).
func TestRefusalsAreNotFailures(t *testing.T) {
	x, other := newShop(t, "marketing-refusals", "{}"), newShop(t, "marketing-other", "{}")
	for _, field := range []string{"startsAt", "endsAt"} {
		x.want(400, `"param":"`+field+`"`, "POST", "/v1/admin/discounts", `{"type":"fixed","value":1,"`+field+`":"soon"}`)
	}
	x.want(400, `"param":"value"`, "POST", "/v1/admin/discounts", `{"type":"fixed","value":2147483648}`)
	id := x.texts("with p as (insert into promotion (store_id, code, type, value) values ($store, 'AFF', 'percentage', 10) returning id) insert into affiliate (store_id, promotion_id, email, access_token) select $store, id, 'a@example.com', 'synthetic-refusals' from p returning promotion_id::text")[0]
	x.want(200, id, "PATCH", "/v1/admin/discounts/"+id, "{}")
	free := x.texts("insert into promotion (store_id, code, type, value) values ($store, 'FREE', 'fixed', 10) returning id::text")[0]
	x.want(409, "already exists: AFF", "PATCH", "/v1/admin/discounts/"+free, `{"code":"AFF"}`)
	x.want(200, free, "PATCH", "/v1/admin/discounts/"+free, `{"code":"FREE","value":11}`)
	x.want(409, "disable it instead", "DELETE", "/v1/admin/discounts/"+id, "")
	other.want(200, "SHARED-CODE", "POST", "/v1/admin/gift-cards", `{"balance":5,"code":"SHARED-CODE"}`)
	x.want(409, "already exists", "POST", "/v1/admin/gift-cards", `{"balance":5,"code":"SHARED-CODE"}`)
	x.want(400, `"param":"balance"`, "POST", "/v1/admin/gift-cards", `{"balance":-1}`)
	card := x.texts("insert into gift_card (store_id, code, initial_balance, balance) values ($store, 'FULL', 2147483647, 2147483647) returning id::text")[0]
	x.want(400, "too large", "PATCH", "/v1/admin/gift-cards/"+card, `{"adjust":1}`)
}

// Whoever has the whole code can spend the card: readers and agents see the end of it only.
func TestReadersSeeTheEndOfAGiftCardCode(t *testing.T) {
	x := newShop(t, "marketing-readers", "{}")
	x.want(200, "LONGENOUGH-1234", "POST", "/v1/admin/gift-cards", `{"balance":5,"code":"LONGENOUGH-1234"}`)
	x.want(200, "TINY", "POST", "/v1/admin/gift-cards", `{"balance":5,"code":"TINY"}`)
	for _, role := range []string{"owner", "manager", "staff"} {
		x.texts("update admin_user_store set role = '" + role + "' where store_id = $store returning role::text")
		x.want(200, `"LONGENOUGH-1234"`, "GET", "/v1/admin/gift-cards", "")
	}
	short := func(who string) {
		if all := x.want(200, `"••••1234"`, "GET", "/v1/admin/gift-cards", ""); strings.Contains(all, "LONG") || strings.Contains(all, "TINY") {
			t.Errorf("%s sees %s", who, all)
		}
	}
	x.texts("update admin_user_store set role = 'read_only' where store_id = $store returning role::text")
	short("a reader")
	x.token = "sra_synthetic-reader"
	x.texts(`with u as (insert into admin_user (email, kind) values ('agent@example.com', 'agent') returning id), m as (insert into admin_user_store (admin_user_id, store_id, role) select id, $store, 'manager' from u)
		insert into admin_api_token (admin_user_id, store_id, name, token_hash) select id, $store, 'agent', encode(sha256('` + x.token + `'), 'hex') from u returning id::text`)
	short("an agent")
}

func TestListServerTrouble(t *testing.T) {
	x := newShop(t, "marketing-lists", `{"listmonk":{"url":"http://lists.example.com","apiUser":"api","apiToken":"synthetic-hidden","listId":7}}`)
	x.w.Answer(http.StatusInternalServerError, "stack trace of the list server", 9)
	if answer := x.want(409, "listmonk /api/lists?per_page=100 500", "GET", "/v1/admin/marketing/lists", ""); strings.Contains(answer, "stack") {
		t.Error("the server's text was shown")
	}
	x.w.Answer(http.StatusOK, "<html>", 9)
	x.want(409, "no usable answer", "GET", "/v1/admin/marketing/lists", "")
	for address, why := range map[string]string{"http://inside.example.com": "private network", "http://missing.example.com": "could not be resolved"} {
		x.want(400, why, "PATCH", "/v1/admin/marketing/config", `{"url":"`+address+`","apiUser":"a","apiToken":"b"}`)
	}
	x.w.Provider.Close()
	x.want(409, "could not be reached", "GET", "/v1/admin/marketing/lists", "")
	if answer := x.want(200, `"configured":true`, "GET", "/v1/admin/marketing/config", ""); strings.Contains(answer, "hidden") {
		t.Error("the password was shown")
	}
}

// The password of the list server goes nowhere without encryption: not when it is saved, not later.
func TestTheListServerNeedsHTTPS(t *testing.T) {
	x := newShop(t, "marketing-https", `{"listmonk":{"url":"http://lists.example.com","apiUser":"api","apiToken":"synthetic-hidden","listId":7}}`)
	dialed := 0
	out, err := outbound.New(outbound.Options{Env: "test", TestLookup: replay.Lookup, TestDial: func(context.Context, string, string) (net.Conn, error) {
		dialed++
		return nil, errors.New("not here")
	}})
	if err != nil {
		t.Fatal(err)
	}
	x.s.Outbound = out
	x.want(400, "must start with https://", "PATCH", "/v1/admin/marketing/config", `{"url":"http://lists.example.com","apiUser":"api","apiToken":"new","listId":7}`)
	x.want(400, "must start with https://", "GET", "/v1/admin/marketing/lists", "")
	x.texts("insert into subscriber (store_id, email, status, kind) values ($store, 'new@example.com', 'confirmed', 'newsletter') returning id::text")
	if _, _, failures, err := (&delivery.Subscribers{DB: testdb.Open(t, "2"), Send: out, Log: slog.New(slog.DiscardHandler), Key: masterKey(t)}).Pass(t.Context()); err != nil || failures == 0 || dialed != 0 {
		t.Errorf("the worker: %d failures, %v, %d connections", failures, err, dialed)
	}
	x.texts("delete from subscriber where store_id = $store returning id::text")
	x.want(409, "could not be reached", "PATCH", "/v1/admin/marketing/config", `{"url":"https://lists.example.com","apiUser":"api","apiToken":"new","listId":7}`)
	if dialed != 1 {
		t.Errorf("%d connections to the https address", dialed)
	}
}

type listCalls []string

func (c *listCalls) Do(_ context.Context, r outbound.Request) (*outbound.Response, error) {
	*c = append(*c, r.Method+" "+r.Header.Get("Authorization"))
	return &outbound.Response{Status: http.StatusOK, Body: []byte(`{"data":{"id":1,"email":"new@example.com","status":"enabled","lists":[{"id":7,"subscription_status":"confirmed"}]}}`)}, nil
}

// A saved Listmonk key is sealed, and both the admin and the worker use it. One that is still in the settings works too (#685).
func TestTheListServersKeyIsSealed(t *testing.T) {
	x := newShop(t, "marketing-key", `{"listmonk":{"url":"http://lists.example.com","apiUser":"api","apiToken":"plain-key","listId":7}}`)
	db := testdb.Open(t, "2")
	uses := func(key string) {
		t.Helper()
		l, err := x.s.serverFor(t.Context(), x.id)
		if err != nil || l == nil || l.token.Reveal() != key {
			t.Fatalf("the admin: %+v %v", l, err)
		}
		x.texts("insert into subscriber (store_id, email, status, kind) values ($store, 'new@example.com', 'confirmed', 'newsletter') returning id::text")
		var calls listCalls
		// The pass serves every store of the database, those of other tests too.
		if _, _, _, err := (&delivery.Subscribers{DB: db, Send: &calls, Log: slog.New(slog.DiscardHandler), Key: masterKey(t)}).Pass(t.Context()); err != nil || !slices.Contains(calls, "POST Basic "+base64.StdEncoding.EncodeToString([]byte("api:"+key))) {
			t.Fatalf("the worker: %v %v", calls, err)
		}
		x.texts("delete from subscriber where store_id = $store returning id::text")
	}
	uses("plain-key")
	x.w.Answer(http.StatusOK, `{"data":{"id":7,"total":1}}`, 9)
	x.want(200, `"ok":true`, "PATCH", "/v1/admin/marketing/config", `{"url":"http://lists.example.com","apiUser":"api","apiToken":"sealed-key"}`)
	uses("sealed-key")
	if left := x.texts("select config::text from store where id = $store")[0]; strings.Contains(left, "-key") {
		t.Errorf("the settings still hold a key: %s", left)
	}
	if row := x.texts("select s::text from store_secret s where store_id = $store and provider = 'listmonk'"); len(row) != 1 || strings.Contains(row[0], "sealed-key") {
		t.Errorf("sealed as %v", row)
	}
	key := x.s.Key
	x.s.Key = secrets.Key{}
	x.w.Answer(http.StatusOK, `{"data":{"id":7,"total":1}}`, 9)
	x.texts("delete from store_secret where store_id = $store returning id::text")
	x.want(409, "MASTER_KEY_MISSING", "PATCH", "/v1/admin/marketing/config", `{"url":"http://lists.example.com","apiUser":"api","apiToken":"never-saved"}`)
	x.s.Key = key
	x.w.Answer(http.StatusOK, `{"data":{"id":7,"total":1}}`, 9)
	x.want(200, `"ok":true`, "PATCH", "/v1/admin/marketing/config", `{"url":"http://lists.example.com","apiUser":"api","apiToken":"sealed-key"}`)
	x.texts("update store_secret set ciphertext = 'AAAA' where store_id = $store returning id::text")
	if _, err := x.s.serverFor(t.Context(), x.id); err == nil {
		t.Error("a key that cannot be opened must be an error")
	}
}

// The ledger of a card adds up to its balance, however many adjust it at once.
func TestGiftCardAdjustmentsWait(t *testing.T) {
	x := newShop(t, "marketing-cards", "{}")
	card := x.texts("with g as (insert into gift_card (store_id, code, initial_balance, balance) values ($store, 'RACE', 100, 100) returning id) insert into gift_card_transaction (store_id, gift_card_id, amount) select $store, id, 100 from g returning gift_card_id::text")[0]
	codes := make(chan int)
	for range 8 {
		go func() { c, _ := x.ask("PATCH", "/v1/admin/gift-cards/"+card, `{"adjust":-30}`); codes <- c }()
	}
	for range 8 {
		if c := <-codes; c != 200 {
			t.Errorf("status %d", c)
		}
	}
	if got := x.texts("select balance || ' ' || (select sum(amount) from gift_card_transaction where gift_card_id = g.id) from gift_card g where id = '" + card + "'")[0]; got != "0 0" {
		t.Errorf("balance and ledger %s", got)
	}
}

// A change sent twice, because its answer was lost, is made once.
func TestARepeatedGiftCardChangeCountsOnce(t *testing.T) {
	x := newShop(t, "marketing-repeat", "{}")
	card := x.texts("insert into gift_card (store_id, code, initial_balance, balance) values ($store, 'TWICE', 100, 100) returning id::text")[0]
	for _, want := range []int{200, 409} {
		if c, b := x.ask("PATCH", "/v1/admin/gift-cards/"+card, `{"adjust":25,"expectedBalance":100}`); c != want {
			t.Errorf("status %d %s, want %d", c, b, want)
		}
	}
	if got := x.texts("select balance::text from gift_card where id = '" + card + "'")[0]; got != "125" {
		t.Errorf("balance %s", got)
	}
}

func TestAppSiteAssociation(t *testing.T) {
	x := newShop(t, "marketing-aasa", "{}")
	const path = "/.well-known/apple-app-site-association"
	x.s.AppLinks = []func() obj{func() obj {
		return obj{kv("applinks", obj{kv("details", []any{})}), kv("webcredentials", obj{kv("apps", []any{"TEAM.two", "TEAM.three"})})}
	}}
	x.want(200, `{"webcredentials":{"apps":["TEAM.one","TEAM.two","TEAM.three"]},"applinks":{"details":[]}}`, "GET", path, "")
	x.s.AppIDs, x.s.AppLinks = " , ", nil
	x.want(404, "NOT_FOUND", "GET", path, "")
}
