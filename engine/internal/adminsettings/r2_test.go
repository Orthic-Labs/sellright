package adminsettings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

var firstAccount, secondAccount, keyID = strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)

// fakeR2 is Cloudflare's own side of R2: accounts, buckets and their settings.
type fakeR2 struct {
	mu       sync.Mutex
	accounts []string
	buckets  map[string]string // name: its rules for browsers as JSON, "" is none
	managed  bool
	custom   string // the domains of every bucket as JSON
	owned    bool   // the key belongs to the account, not to a person
	refuse   string // the part of a path that is refused
	code     int
	sent     []string
}

func (f *fakeR2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	say := func(status, code int, result string) {
		w.WriteHeader(status)
		if status > 299 {
			_, _ = fmt.Fprintf(w, `{"success":false,"errors":[{"code":%d,"message":"%s"}]}`, code, r.Header.Get("Authorization"))
			return
		}
		_, _ = fmt.Fprintf(w, `{"success":true,"errors":[],"result":%s}`, result)
	}
	if r.Header.Get("Authorization") != "Bearer "+goodKey {
		say(400, 6003, "")
		return
	}
	if f.refuse != "" && strings.Contains(r.URL.Path, f.refuse) {
		say(403, f.code, "")
		return
	}
	if r.Method != "GET" {
		f.sent = append(f.sent, r.Method+" "+r.URL.Path)
	}
	active := `{"id":"` + keyID + `","status":"active"}`
	base := "/accounts/" + firstAccount
	name, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, base+"/r2/buckets/"), "/")
	rules, there := f.buckets[name]
	switch {
	case r.URL.Path == "/accounts":
		all := make([]string, len(f.accounts))
		for i, id := range f.accounts {
			all[i] = `{"id":"` + id + `","name":"Account ` + id[:1] + `"}`
		}
		say(200, 0, "["+strings.Join(all, ",")+"]")
	case r.URL.Path == "/user/tokens/verify" && !f.owned, r.URL.Path == base+"/tokens/verify" && f.owned:
		say(200, 0, active)
	case strings.HasSuffix(r.URL.Path, "/tokens/verify"):
		say(401, 1000, "")
	case r.URL.Path == base+"/r2/buckets" && r.Method == "POST":
		var body struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.buckets[body.Name] = ""
		say(200, 0, `{"name":"`+body.Name+`"}`)
	case !there:
		say(404, 10006, "")
	case rest == "":
		say(200, 0, `{"name":"`+name+`"}`)
	case rest == "domains/managed":
		say(200, 0, fmt.Sprintf(`{"enabled":%t}`, f.managed))
	case rest == "domains/custom":
		say(200, 0, `{"domains":[`+f.custom+`]}`)
	case rest == "cors" && r.Method == "PUT":
		var body struct{ Rules json.RawMessage }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.buckets[name] = string(body.Rules)
		say(200, 0, `{}`)
	case rest == "cors" && rules == "":
		say(404, 10059, "")
	case rest == "cors":
		say(200, 0, `{"rules":`+rules+`}`)
	default:
		say(404, 0, "")
	}
}

// slow is a bucket that does not know a new key at first.
type slow struct {
	shelf
	refusals int
}

func (b *slow) Do(ctx context.Context, r outbound.Request) (*outbound.Response, error) {
	if b.refusals > 0 {
		b.refusals--
		return &outbound.Response{Status: 403, Header: http.Header{}}, nil
	}
	if r.Header != nil {
		r.Header.Set("Authorization", strings.Replace(r.Header.Get("Authorization"), "Credential="+keyID+"/", "Credential=AKIDEXAMPLE1/", 1))
	}
	return b.shelf.Do(ctx, r)
}

func TestConnectR2(t *testing.T) {
	was := settle
	settle = 0
	t.Cleanup(func() { settle = was })
	x := newShop(t, "storage-r2", `{}`)
	const at = "/v1/admin/storage/r2"
	r2 := &fakeR2{accounts: []string{firstAccount}, buckets: map[string]string{}}
	srv := httptest.NewServer(r2)
	t.Cleanup(srv.Close)
	key, err := secrets.ParseKey(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	edge, err := cache.New(context.Background(), x.s.DB, cache.Config{StorefrontURL: "https://store.example.net"}, slog.New(slog.DiscardHandler), cache.Options{Key: key, TestEndpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	x.s.Cache = edge
	store := &slow{shelf: shelf{objects: map[string][]byte{}}}
	x.s.storage = store
	body := func(token, bucket, more string) string {
		return `{"token":"` + token + `","bucket":"` + bucket + `","origin":"https://admin.example.com"` + more + `}`
	}
	good := body(goodKey, "blades-originals", "")

	x.want(400, "not a Cloudflare API token", "POST", at, body("short", "blades-originals", ""))
	x.want(400, "A bucket name has", "POST", at, body(goodKey, "Blades.Originals", ""))
	x.want(400, "must start with https", "POST", at, strings.Replace(good, "https://admin", "http://admin", 1))
	if s := x.want(400, "Cloudflare refused this key", "POST", at, body("synthetic-other-token-0000001", "blades-originals", "")); strings.Contains(s, "synthetic") {
		t.Error("an answer repeats a key:", s)
	}
	if status, answer := x.as(x.member("manager"), "POST", at, good); status != 403 {
		t.Error("a manager connected a bucket:", status, answer)
	}
	for _, c := range []struct {
		refuse, want string
		code         int
	}{{"/r2/", "R2 is not switched on", 10042}, {"/r2/", "may not manage R2", 10000}, {"/verify", "may not manage R2", 1000}} {
		r2.refuse, r2.code = c.refuse, c.code
		x.want(400, c.want, "POST", at, good)
	}
	r2.refuse, r2.accounts = "", nil
	x.want(400, "does not see your Cloudflare account", "POST", at, good)

	// A key for two accounts: the owner says which one.
	r2.accounts = []string{firstAccount, secondAccount}
	x.want(200, `{"connected":false,"accounts":[{"id":"`+firstAccount+`","name":"Account a"},{"id":"`+secondAccount+`","name":"Account b"}]}`, "POST", at, good)
	x.want(400, "does not see your Cloudflare account", "POST", at, body(goodKey, "blades-originals", `,"account":"../../zones"`))
	if len(r2.sent) != 0 {
		t.Error("something was changed at Cloudflare:", r2.sent)
	}

	// The bucket is made, but does not take the key: nothing is saved.
	store.refusals = 1000
	x.want(400, "refused the access key while writing", "POST", at, body(goodKey, "blades-originals", `,"account":"`+firstAccount+`"`))
	x.want(200, `{"config":null,"secretConfigured":false,"watermark":null}`, "GET", "/v1/admin/storage/settings", "")

	// A bucket that is there is used as it is. A new key is refused for a moment.
	store.refusals, r2.accounts, r2.owned = 3, []string{firstAccount}, true
	x.want(200, `{"connected":true,"bucket":"blades-originals","made":false}`, "POST", at, good)
	x.want(200, `{"connected":true,"bucket":"new-ones","made":true}`, "POST", at, body(goodKey, "new-ones", ""))
	seen := x.want(200, `"secretConfigured":true`, "GET", "/v1/admin/storage/settings", "")
	if !strings.Contains(seen, `"endpoint":"https://`+firstAccount+`.r2.cloudflarestorage.com","region":"auto","bucket":"new-ones","accessKeyId":"`+keyID+`","verifiedAt":"`) {
		t.Error(seen)
	}
	if len(store.objects) > 0 {
		t.Error("the test object stays")
	}
	sum := sha256.Sum256([]byte(goodKey))
	b, err := x.s.Bucket(t.Context(), x.texts("select id::text from store where id = $store")[0])
	if err != nil || b == nil || b.Secret.Reveal() != hex.EncodeToString(sum[:]) {
		t.Error("the bucket's key does not follow from Cloudflare's:", err)
	}
	kept := strings.Join(x.texts("select row_to_json(s)::text from store_secret s where store_id = $store union all select config::text from store where id = $store union all select row_to_json(a)::text from audit_log a where store_id = $store"), "\n")
	if strings.Contains(kept, goodKey) || strings.Contains(kept, hex.EncodeToString(sum[:])) || !strings.Contains(kept, `"s3"`) {
		t.Error("a key is stored in the clear, or not at all")
	}

	// The rule for uploads is added once, and what was there stays.
	const mine = `{"allowed":{"headers":["content-type"],"methods":["PUT"],"origins":["https://admin.example.com"]},"maxAgeSeconds":3600}`
	if got := r2.buckets["new-ones"]; got != "["+mine+"]" {
		t.Error("the rule of a new bucket:", got)
	}
	const other = `{"allowed":{"methods":["GET"],"origins":["https://other.example.com"]},"id":"theirs"}`
	r2.buckets["new-ones"] = "[" + other + "]"
	x.want(200, `"made":false`, "POST", at, body(goodKey, "new-ones", ""))
	both := r2.buckets["new-ones"]
	if !strings.Contains(both, `"id":"theirs"`) || !strings.Contains(both, "https://other.example.com") || !strings.Contains(both, mine) {
		t.Error("the rules after connecting again:", both)
	}
	r2.sent = nil
	x.want(200, `"made":false`, "POST", at, body(goodKey, "new-ones", ""))
	if len(r2.sent) != 0 {
		t.Error("a bucket that is ready was changed:", r2.sent)
	}

	// A bucket that the public can read is refused, and the one that is connected stays.
	r2.managed = true
	x.want(400, "at its r2.dev address", "POST", at, good)
	r2.managed, r2.custom = false, `{"domain":"old.example.com","enabled":false},{"domain":"photos.example.com","enabled":true}`
	x.want(400, "Anyone can read this bucket at photos.example.com", "POST", at, good)
	x.want(200, `"bucket":"new-ones"`, "GET", "/v1/admin/storage/settings", "")
}
