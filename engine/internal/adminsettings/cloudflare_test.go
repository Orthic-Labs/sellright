package adminsettings

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// fakeZone is Cloudflare with one account that holds example.com.
type fakeZone struct {
	mu      sync.Mutex
	refuse  string // the part of a path that the key may not use
	pending bool
	records map[string]string // name: the record as JSON
	purged  []string
}

func (z *fakeZone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+goodKey || z.refuse != "" && strings.Contains(r.URL.Path, z.refuse) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"success":false,"errors":[{"message":"token `+r.Header.Get("Authorization")+`"}]}`)
		return
	}
	result := ""
	switch name := r.URL.Query().Get("name"); r.URL.Path {
	case "/zones":
		if name == "example.com" {
			result = `{"id":"` + strings.Repeat("a", 32) + `","name":"example.com","status":"` + map[bool]string{true: "pending", false: "active"}[z.pending] + `"}`
		}
	case "/zones/" + strings.Repeat("a", 32) + "/dns_records":
		result = z.records[name]
	case "/zones/" + strings.Repeat("a", 32) + "/purge_cache":
		var body struct{ Files, Hosts []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		z.purged = append(z.purged, append(body.Files, body.Hosts...)...)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = io.WriteString(w, `{"success":true,"result":[`+result+`]}`)
}

func (z *fakeZone) taken() []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	out := z.purged
	z.purged = nil
	return out
}

const goodKey = "synthetic-cloudflare-token-000001"

func TestCloudflare(t *testing.T) {
	x := newShop(t, "cloudflare-settings", `{"storefrontUrl":"https://www.shop.example.com","hostnames":["www.shop.example.com"]}`)
	const at = "/v1/admin/cloudflare/settings"
	x.want(200, `"managedByServer":true`, "GET", at, "") // the harness has a zone in its environment
	x.want(409, "server's configuration", "PUT", at, `{"token":"`+goodKey+`"}`)

	zone := &fakeZone{records: map[string]string{"www.shop.example.com": `{"type":"CNAME","proxied":true}`}}
	srv := httptest.NewServer(zone)
	t.Cleanup(srv.Close)
	key, err := secrets.ParseKey(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := cache.New(context.Background(), x.s.DB, cache.Config{StorefrontURL: "https://store.example.net"}, slog.New(slog.DiscardHandler), cache.Options{Key: key, TestEndpoint: srv.URL, TestBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	x.s.Cache, x.s.configs.Cache = edge, edge
	const none = `{"address":"https://www.shop.example.com","reason":null,"managedByServer":false,"connection":null}`
	x.want(200, none, "GET", at, "")
	if edge.Configured(t.Context(), x.slug) || edge.PurgeURLs(t.Context(), x.slug, []string{"https://www.shop.example.com/"}) {
		t.Error("a store without a connection purges")
	}

	x.want(400, "Paste the key first", "PUT", at, `{}`)
	x.want(400, "not a Cloudflare API token", "PUT", at, `{"token":"has spaces and more than twenty letters"}`)
	if s := x.want(400, "Cloudflare refused this key", "PUT", at, `{"token":"synthetic-other-token-0000001"}`); strings.Contains(s, "synthetic") {
		t.Error("an answer repeats a key:", s)
	}
	for _, c := range []struct {
		refuse, want string
		pending      bool
	}{{"dns_records", "not allowed to read the DNS records of example.com", false}, {"purge_cache", "not allowed to clear the cache of example.com", false}, {"", "example.com is not active", true}} {
		zone.refuse, zone.pending = c.refuse, c.pending
		x.want(400, c.want, "PUT", at, `{"token":"`+goodKey+`"}`)
	}
	zone.refuse, zone.pending = "", false
	x.want(200, none, "GET", at, "") // nothing of a key that does not work stays
	if n := x.texts("select count(*)::text from store_secret where store_id = $store")[0]; n != "0" {
		t.Error("a refused key was saved")
	}
	if status, answer := x.as(x.member("manager"), "PUT", at, `{"token":"`+goodKey+`"}`); status != 403 {
		t.Error("a manager connected Cloudflare:", status, answer)
	}

	zone.taken()
	const made = `"connection":{"zone":"example.com","address":"https://www.shop.example.com","proxied":true,"checkedAt":"`
	x.want(200, made, "PUT", at, `{"token":" `+goodKey+` "}`)
	edge.Wait()
	if got := zone.taken(); !slices.Contains(got, "www.shop.example.com") {
		t.Error("connecting does not clear the shop:", got)
	}
	x.want(200, made, "GET", at, "")
	kept := strings.Join(x.texts("select row_to_json(s)::text from store_secret s where store_id = $store union all select config::text from store where id = $store union all select row_to_json(a)::text from audit_log a where store_id = $store"), "\n")
	if strings.Contains(kept, goodKey) || !strings.Contains(kept, `"cloudflare"`) {
		t.Error("the key is stored in the clear, or not at all")
	}

	// A purge goes to the store's own address, whatever address the server's settings name; other hosts stay as they are.
	if !edge.Configured(t.Context(), x.slug) || !edge.PurgeURLs(t.Context(), x.slug, []string{"https://store.example.net/shop/", "https://store.example.network/", "https://www.shop.example.com/blog/"}) {
		t.Error("a connected store does not purge")
	}
	if got := zone.taken(); !slices.Equal(got, []string{"https://www.shop.example.com/shop/", "https://store.example.network/", "https://www.shop.example.com/blog/"}) {
		t.Error("purged", got)
	}
	if edge.PurgeHost(t.Context(), x.slug) != cache.Purged || !slices.Equal(zone.taken(), []string{"www.shop.example.com"}) {
		t.Error("maintenance does not clear the shop's own address")
	}
	if edge.Configured(t.Context(), "no-such-store") {
		t.Error("another store has this one's connection")
	}

	// A wildcard record stands for the address only without a record of its own.
	zone.records = map[string]string{"*.shop.example.com": `{"type":"A","proxied":true}`, "www.shop.example.com": `{"type":"A","proxied":false}`}
	x.want(200, `"proxied":false`, "PUT", at, `{}`)
	delete(zone.records, "www.shop.example.com")
	x.want(200, `"proxied":true`, "PUT", at, `{}`)

	// Settings of the server win over the connection.
	if m, err := cache.New(context.Background(), x.s.DB, cache.Config{StorefrontURL: "https://store.example.net", Token: "synthetic", Zone: "server"}, slog.New(slog.DiscardHandler), cache.Options{Key: key, TestEndpoint: srv.URL}); err != nil || !m.Managed(x.slug) || m.PurgeURLs(t.Context(), x.slug, []string{"https://store.example.net/"}) {
		t.Error("the connection wins over the server's settings", err)
	}

	x.want(200, `{"ok":true}`, "DELETE", at, "")
	edge.Wait()
	x.want(200, none, "GET", at, "")
	if n := x.texts("select count(*)::text from store_secret where store_id = $store")[0]; n != "0" || edge.Configured(t.Context(), x.slug) {
		t.Error("the key outlives the connection")
	}
}
