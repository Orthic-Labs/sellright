package cart_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/cart/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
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

// stubStripe is the stub the generator uses for the Stripe side.
type stubStripe struct{ db *tenancy.DB }

func (stubStripe) Discoverable(_ context.Context, st *cart.Store) (bool, error) {
	return strings.Contains(string(st.Config), `"stubStripe"`), nil
}

func (s stubStripe) run(ctx context.Context, storeID string, sql ...string) error {
	return s.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		for _, q := range sql {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s stubStripe) DiscoverUntracked(ctx context.Context, storeID string, o cart.UnpaidOrder) (bool, error) {
	if strings.Contains(string(o.Metadata), `"stubHeld"`) {
		return true, nil
	}
	return false, s.run(ctx, storeID, `UPDATE "order" SET metadata = coalesce(metadata, '{}'::jsonb) || '{"stripeDiscovery":{"checkedAt":"x"}}'::jsonb WHERE id = '`+o.ID+`'`)
}

func (s stubStripe) CancelIntents(ctx context.Context, storeID, orderID, _ string) error {
	return s.run(ctx, storeID, "UPDATE payment_attempt SET status = 'cancelled' WHERE order_id = '"+orderID+"' AND operation = 'intent' AND status = 'open'",
		`UPDATE "order" SET state = 'Paid' WHERE id = '`+orderID+`' AND metadata ? 'stubPaid'`)
}

type app struct {
	db        *tenancy.DB
	cart      *cart.Service
	locker    *locks.Locker
	handler   http.Handler
	mu        sync.Mutex
	published []string
}

func newApp(t *testing.T, pool string) *app {
	t.Helper()
	db := testdb.Open(t, pool)
	locker := locks.New(db)
	points := loyalty.New(locker, func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil })
	holds, err := reservation.New(db, locker, credit.New(locker, quiet).ReleaseCancelledOrder, quiet)
	if err != nil {
		t.Fatal(err)
	}
	authConfig, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	a := &app{db: db, locker: locker}
	a.cart, err = cart.New(cart.Deps{DB: db, StoreFor: func(r *http.Request) (*cart.Store, error) {
		return db.StoreBySlug(r.Context(), r.Header.Get("X-Store-Slug"))
	},
		Auth: auth.New(authConfig, db, quiet), Limiter: ratelimit.New(ratelimit.Config{Memory: true}, db), ClientIP: func(*http.Request) string { return "192.0.2.1" },
		Lifecycle: cart.Lifecycle{AbandonAfterHours: 4, TTLDays: 1}, Locker: locker, Loyalty: points, Reservations: holds, Stripe: stubStripe{db},
		StockChanged: func(slug string) { a.mu.Lock(); defer a.mu.Unlock(); a.published = append(a.published, slug) }})
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	for pattern, h := range map[string]func(http.ResponseWriter, *http.Request) error{
		"POST /v1/shop/cart": a.cart.Create, "POST /v1/shop/cart/estimate": a.cart.Estimate, "POST /v1/shop/cart/legacy-migration": a.cart.MigrateLegacy,
		"GET /v1/shop/cart/{token}": a.cart.Get, "PATCH /v1/shop/cart/{token}": a.cart.Identify, "PATCH /v1/shop/cart/{token}/lines": a.cart.UpdateLines,
		"POST /v1/shop/cart/{token}/express-quote": a.cart.ExpressQuote, "POST /v1/shop/cart/{token}/reopen": a.cart.Reopen, "POST /v1/shop/cart/{token}/merge": a.cart.Merge,
	} {
		r.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, quiet, false, err)
			}
		})
	}
	a.handler = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(r)))
	return a
}

var (
	newToken = regexp.MustCompile(`"token":"([0-9a-f]{8}-[0-9a-f-]{27})"`)
	seconds  = regexp.MustCompile(`in \d+s"`)
	madeRef  = regexp.MustCompile(`\{new:(\d+)\}`)
)

// serve answers one request. It is safe for concurrent use.
func (a *app) serve(method, path string, body *string, headers map[string]string) *httptest.ResponseRecorder {
	var in io.Reader
	if body != nil {
		in = strings.NewReader(*body)
	}
	r := httptest.NewRequest(method, "http://shop.invalid"+strings.NewReplacer(`"`, "%22", "[", "%5B", "]", "%5D").Replace(path), in)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	a.handler.ServeHTTP(w, r)
	return w
}

// The scenarios are random shops and shoppers answered by the TypeScript HTTP app (testdata/README.md): status, cache
// policy, body bytes and all rows must match. ENGINE_CART_CORPUS points at a larger generated file.
func TestMatchesTypeScriptScenarios(t *testing.T) {
	replayRequests(t, "scenarios.jsonl.gz", "ENGINE_CART_CORPUS", []string{"POST ", "POST /estimate", "GET /:token", "PATCH /:token", "PATCH /:token!", "PATCH /:token/lines", "PATCH /:token/lines!", "POST /:token/express-quote", "POST /:token/express-quote!",
		"POST /:token/reopen", "POST /:token/reopen!", "POST /:token/merge", "POST /:token/merge!", "POST /legacy-migration", "POST /legacy-migration!"})
}

// Requests with one corrupted field. ENGINE_CART_INPUT_CORPUS points at a larger generated file.
func TestMatchesTypeScriptValidation(t *testing.T) {
	replayRequests(t, "input.jsonl.gz", "ENGINE_CART_INPUT_CORPUS", []string{"POST !", "POST /estimate!", "PATCH /none!", "PATCH /none/lines!", "POST /none/express-quote!", "POST /legacy-migration!", "POST /:token/express-quote"})
}

func replayRequests(t *testing.T, file, env string, want []string) {
	t.Helper()
	a := newApp(t, "4")
	store, created := "", []string{}
	statuses := map[int]int{}
	replay.Scenarios(t, owner(t), file, env, want, func(id, _ string, o *replay.Op) string {
		if id != store {
			store, created = id, nil
		}
		var c struct {
			Method, Path, Text, Cache string
			Body                      *string
			Headers                   map[string]string
			Status                    int
			Published                 []string
		}
		if err := o.Decode(&c); err != nil {
			return err.Error()
		}
		statuses[c.Status]++
		path := madeRef.ReplaceAllStringFunc(c.Path, func(s string) string {
			n, _ := strconv.Atoi(madeRef.FindStringSubmatch(s)[1])
			return created[n]
		})
		a.published = []string{}
		w := a.serve(c.Method, path, c.Body, c.Headers)
		text := w.Body.String()
		if m := newToken.FindStringSubmatch(text); w.Code == 200 && m != nil && !slices.Contains(created, m[1]) {
			created = append(created, m[1])
		}
		text = seconds.ReplaceAllString(newToken.ReplaceAllString(text, `"token":"*"`), `in Ns"`)
		switch {
		case w.Code != c.Status:
			return fmt.Sprintf("status %d, want %d\n got: %.700s\nwant: %.700s", w.Code, c.Status, text, c.Text)
		case text != c.Text:
			at := 0
			for at < min(len(text), len(c.Text)) && text[at] == c.Text[at] {
				at++
			}
			return fmt.Sprintf("body differs at byte %d\n got: ...%.400s\nwant: ...%.400s", at, text[max(0, at-60):], c.Text[max(0, at-60):])
		case w.Header().Get("Cache-Control") != c.Cache:
			return fmt.Sprintf("cache-control %q, want %q", w.Header().Get("Cache-Control"), c.Cache)
		case !slices.Equal(a.published, c.Published):
			return fmt.Sprintf("published %q, want %q", a.published, c.Published)
		}
		return ""
	})
	b, _ := json.Marshal(statuses)
	t.Logf("statuses: %s", b)
}
