package marketing

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog"
	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/affiliate"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err }, Texts: func(sql string) (out []string, err error) {
		rows, err := c.Query(context.Background(), sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}}
}

func none(string) (string, bool) { return "", false }

// masterKey is the installation's key in these tests.
func masterKey(t *testing.T) secrets.Key {
	k, err := secrets.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// open builds the service around one scenario's stand-ins.
func open(t *testing.T, db *tenancy.DB, w *replay.World) (*Service, http.Handler, func()) {
	quiet := slog.New(slog.DiscardHandler)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	config, err := auth.ConfigFromLookup(none)
	must(err)
	limits, err := ratelimit.ConfigFromLookup(none)
	must(err)
	out, err := outbound.New(outbound.Options{Env: "test", TestLookup: replay.Lookup, TestDial: w.Dial, TestPlain: true})
	must(err)
	edge, err := cache.New(context.Background(), db, cache.Config{StorefrontURL: "https://store.example.com", Token: "synthetic", Zone: "synthetic"}, quiet,
		cache.Options{TestEndpoint: w.Edge.URL + "/client/v4", TestBackoff: time.Millisecond})
	must(err)
	mail := effects.Config{StorefrontURL: "https://store.example.com", SMTPFrom: "shop@default.example.com"}
	sessions, locker, limiter, resolver := auth.New(config, db, quiet), locks.New(db), ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), stores.NewResolver(db, false, "none", nil)
	points := loyalty.New(locker, letters.New(mail).Points)
	partners, err := affiliate.New(affiliate.Deps{DB: db, Auth: sessions, Limiter: limiter, ClientIP: limits.ClientIP, StoreBySlug: resolver.BySlug, DefaultSlug: "none", Mail: mail})
	must(err)
	catalogue, err := admincatalog.New(admincatalog.Deps{DB: db, Auth: sessions, Publish: w, Cache: edge, Loyalty: points, Mail: mail, Images: admincatalog.ExecCodec{Command: []string{"false"}}, AssetDir: w.AssetDir, Limiter: limiter,
		ClientIP: limits.ClientIP, StoreChanged: w.StoreChanged, IndexNow: w.IndexNow, Log: quiet})
	must(err)
	s, err := New(Deps{DB: db, Auth: sessions, Cache: edge, Locker: locker, Loyalty: points, Credit: credit.New(locker, quiet), Affiliates: partners, Outbound: out, Limiter: limiter, ClientIP: limits.ClientIP,
		StoreFor: server.StoreFor(resolver), Turnstile: turnstile.Config{}, HTTP: http.DefaultClient, StoreChanged: w.StoreChanged, PublishReview: catalogue.PublishReview, RatingChanged: w.StockChanged,
		AppIDs: " TEAM.one , TEAM.two,,", Log: quiet, Key: masterKey(t)})
	must(err)
	h, err := replay.Stack(s.Routes(), sessions, nil)
	must(err)
	return s, h, edge.Wait
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Run(t, "marketing.jsonl.gz", "ENGINE_MARKETING_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		_, h, wait := open(t, db, w)
		return cardsAsRecorded(h), wait
	})
}

// cardsAsRecorded lets the owner ask for the gift cards in place of readers and agents: the TypeScript engine showed all of them the
// whole codes. TestReadersSeeTheEndOfAGiftCardCode has what they see now.
func cardsAsRecorded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if who := strings.Split(r.Header.Get("Authorization"), "-"); r.Method == http.MethodGet && r.URL.Path == "/v1/admin/gift-cards" && len(who) == 3 && (who[2] == "reader" || who[2] == "agent") {
			r.Header.Set("Authorization", "Bearer synthetic-"+who[1]+"-owner")
		}
		next.ServeHTTP(w, r)
	})
}
