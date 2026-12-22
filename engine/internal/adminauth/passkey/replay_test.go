package passkey

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const masterKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

func lookup(settings map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := settings[name]; return v, ok }
}

func ownerConn(t *testing.T) replay.Owner {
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

// predictable are the challenges and nonces of the recorded requests: sha256("<request id>:<purpose>:<n>"), as the generator makes them.
// Every other random value stays random and is masked in the answer.
type predictable struct {
	mu sync.Mutex
	n  map[string]int
}

func (p *predictable) bytes(ctx context.Context, purpose string, n int) []byte {
	if purpose != "challenge" && purpose != "nonce" {
		return Random(n)
	}
	key := httpx.RequestID(ctx) + ":" + purpose
	p.mu.Lock()
	i := p.n[key]
	p.n[key]++
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(key + ":" + strconv.Itoa(i)))
	return sum[:n]
}

var (
	answerToken = regexp.MustCompile(`"token":"[0-9a-f]{64}"`)
	answerCSRF  = regexp.MustCompile(`"csrfToken":"[0-9a-f]{32}"`)
	answerCode  = regexp.MustCompile(`"[a-z2-7]{4}(?:-[a-z2-7]{4}){3}"`)
	answerWait  = regexp.MustCompile(`try again in \d+s`)
	cookieToken = regexp.MustCompile(`sr_admin=[0-9a-f]{64}`)
	cookieCSRF  = regexp.MustCompile(`sr_csrf=[0-9a-f]{32}`)
)

// answerMask is the twin of answerMask in scripts/oracle/adminauth-passkey.vec.ts: what two runs cannot share.
func answerMask(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		if cookies := w.Header().Values("Set-Cookie"); len(cookies) > 0 {
			masked := make([]string, len(cookies))
			for i, c := range cookies {
				masked[i] = cookieCSRF.ReplaceAllString(cookieToken.ReplaceAllString(c, "sr_admin=<token>"), "sr_csrf=<csrf>")
			}
			w.Header()["Set-Cookie"] = masked
		}
		body := rec.Body.Bytes()
		body = answerToken.ReplaceAll(body, []byte(`"token":"<token>"`))
		body = answerCSRF.ReplaceAll(body, []byte(`"csrfToken":"<csrf>"`))
		body = answerCode.ReplaceAll(body, []byte(`"<code>"`))
		body = answerWait.ReplaceAll(body, []byte("try again in <n>s"))
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	})
}

type fixture struct {
	s       *Service
	handler http.Handler // behind the mask
	raw     http.Handler
}

func openWith(t *testing.T, db *tenancy.DB, enabled bool, tweak func(*Deps)) fixture {
	env := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey, "STOREFRONT_URL": "https://store.example.com"}
	if !enabled {
		env["PASSKEYS_ENABLED"] = "0" // one setting for the sessions and the routes, as in the composition
	}
	config, err := auth.ConfigFromLookup(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	limits, err := ratelimit.ConfigFromLookup(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	sessions := auth.New(config, db, slog.New(slog.DiscardHandler))
	p := &predictable{n: map[string]int{}}
	d := Deps{DB: db, Auth: sessions, Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, PasskeysEnabled: enabled,
		StorefrontURL: env["STOREFRONT_URL"], Log: slog.New(slog.DiscardHandler), Random: p.bytes}
	if tweak != nil {
		tweak(&d)
	}
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	h, err := replay.Stack(s.Routes(), sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{s, answerMask(h), h}
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Run(t, "passkey.jsonl.gz", "ENGINE_PASSKEY_CORPUS", ownerConn(t), func(w *replay.World) (http.Handler, func()) {
		return openWith(t, db, true, nil).handler, func() {}
	})
}

func TestMatchesTypeScriptWhenSwitchedOff(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Run(t, "passkey-off.jsonl.gz", "ENGINE_PASSKEY_OFF_CORPUS", ownerConn(t), func(w *replay.World) (http.Handler, func()) {
		return openWith(t, db, false, nil).handler, func() {}
	})
}
