package jobs_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cart"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/payments"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type answer struct {
	Status int
	Body   *string
	Error  string
}

type sent struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type letter struct {
	Commands []string `json:"commands"`
	Data     string   `json:"data"`
}

type scenario struct {
	Name, Job string
	Opts      struct {
		Limit                   int
		Apply, ValidateOnly     bool
		TTLMin, Minutes, Hours  float64
		RetentionDays, GraceMin float64
	}
	Env     []string
	Seed    []string
	Answers map[string][]answer
	SMTP    []map[string]string
	Dump    []string
	At      int64 // when the source ran it, in ms
	Result  map[string]any
	Sent    []sent
	Mails   []letter
	Rows    []json.RawMessage
}

// receivers stand for everybody the engine sends to.
type receivers struct {
	mu      sync.Mutex
	answers map[string][]answer
	keys    []string
	sent    []sent
}

func (r *receivers) take(s sent) answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, s)
	for _, k := range r.keys {
		if !strings.Contains(s.URL, k) {
			continue
		}
		list := r.answers[k]
		if len(list) > 1 {
			r.answers[k] = list[1:]
		}
		return list[0]
	}
	return answer{Status: 200}
}

// Do is the outbound client. Its own checks have their own tests.
func (r *receivers) Do(_ context.Context, q outbound.Request) (*outbound.Response, error) {
	h := map[string]string{}
	for k, v := range q.Header {
		h[strings.ToLower(k)] = v[0]
	}
	a := r.take(sent{q.URL, q.Method, h, string(q.Body)})
	if a.Error != "" {
		return nil, wireError(a.Error)
	}
	body := "{}"
	if a.Body != nil {
		body = *a.Body
	}
	return &outbound.Response{Status: a.Status, Body: []byte(body)}, nil
}

type wireError string

func (e wireError) Error() string { return string(e) }

func (r *receivers) apple(w http.ResponseWriter, q *http.Request) {
	body, _ := io.ReadAll(q.Body)
	jwt := "bad"
	if strings.Count(q.Header.Get("Authorization"), ".") == 2 {
		jwt = "jwt"
	}
	a := r.take(sent{"https://apns" + q.URL.Path, q.Method, map[string]string{"apns-topic": q.Header.Get("Apns-Topic"), "apns-push-type": q.Header.Get("Apns-Push-Type"), "content-type": q.Header.Get("Content-Type"), "authorization": jwt}, string(body)})
	w.WriteHeader(a.Status)
	if a.Body != nil {
		_, _ = io.WriteString(w, *a.Body)
	}
}

func (r *receivers) openai(w http.ResponseWriter, q *http.Request) {
	body, _ := io.ReadAll(q.Body)
	a := r.take(sent{"https://bzr.openai.com" + strings.ReplaceAll(q.URL.RequestURI(), "+", "%20"), q.Method, map[string]string{"authorization": q.Header.Get("Authorization"), "content-type": q.Header.Get("Content-Type")}, string(body)})
	w.WriteHeader(a.Status)
	if a.Body != nil {
		_, _ = io.WriteString(w, *a.Body)
	}
}

// relay says what it is told to, one script per connection.
type relay struct {
	net.Listener
	mu     sync.Mutex
	script []map[string]string
	mails  []*letter
}

func (r *relay) serve() {
	for {
		c, err := r.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		script := map[string]string{}
		if len(r.script) > 0 {
			script = r.script[0]
		}
		if len(r.script) > 1 {
			r.script = r.script[1:]
		}
		got := &letter{Commands: []string{}}
		r.mails = append(r.mails, got)
		r.mu.Unlock()
		go r.talk(c, script, got)
	}
}

func (r *relay) talk(c net.Conn, script map[string]string, got *letter) {
	defer c.Close()
	say := func(k, def string) (string, bool) {
		v, ok := script[k]
		if !ok {
			v = def
		}
		if v == "" {
			return "", false
		}
		_, err := io.WriteString(c, strings.ReplaceAll(v, "\n", "\r\n")+"\r\n")
		return v, err == nil
	}
	if _, ok := say("greeting", "220 mail.example ESMTP"); !ok {
		return
	}
	in, login := bufio.NewReader(c), 0
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		word, _, _ := strings.Cut(line, " ")
		if word == "EHLO" || word == "HELO" {
			line = word
		}
		r.mu.Lock()
		got.Commands = append(got.Commands, line)
		r.mu.Unlock()
		ok := true
		switch {
		case word == "EHLO":
			_, ok = say("ehlo", "250-mail.example\n250-SMTPUTF8\n250-8BITMIME\n250 AUTH PLAIN LOGIN")
		case word == "HELO":
			_, ok = say("helo", "250 ok")
		case line == "AUTH LOGIN":
			login = 1
			_, ok = say("-", "334 VXNlcm5hbWU6")
		case login == 1:
			login = 2
			_, ok = say("-", "334 UGFzc3dvcmQ6")
		case login == 2 || strings.HasPrefix(line, "AUTH PLAIN"):
			login = 0
			_, ok = say("auth", map[bool]string{true: "235 ok", false: "235 2.7.0 ok"}[word != "AUTH"])
		case word == "MAIL":
			_, ok = say("mail", "250 ok")
		case word == "RCPT":
			_, ok = say("rcpt", "250 ok")
		case word == "DATA":
			var v string
			if v, ok = say("data", "354 go"); ok && (v[0] == '2' || v[0] == '3') {
				var b strings.Builder
				for {
					l, err := in.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					b.WriteString(l)
				}
				r.mu.Lock()
				got.Data = base64.StdEncoding.EncodeToString([]byte(b.String()))
				r.mu.Unlock()
				_, ok = say("end", "250 2.0.0 queued")
			}
		}
		if !ok {
			return
		}
	}
}

func corpus(t *testing.T, each func(scenario)) {
	t.Helper()
	path := os.Getenv("ENGINE_JOBS_CORPUS")
	var r io.Reader
	f, err := os.Open(map[bool]string{true: path, false: "testdata/jobs.jsonl.gz"}[path != ""])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if r = f; path == "" {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	s := bufio.NewScanner(r)
	s.Buffer(nil, 16<<20)
	for s.Scan() {
		var c scenario
		if err := json.Unmarshal(s.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		each(c)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
}

// Every pass sends what the TypeScript pass sends and leaves the rows it leaves.
func TestPassesMatchTypeScript(t *testing.T) {
	owner, db, ctx := testdb.Owner(t), testdb.Open(t, "6"), t.Context()
	app, _ := testdb.Env(t)
	key := newKey(t)
	apple := &receivers{}
	appleServer := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { apple.apple(w, r) }))
	appleServer.EnableHTTP2 = true
	appleServer.StartTLS()
	defer appleServer.Close()
	openaiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { apple.openai(w, r) }))
	defer openaiServer.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mail := &relay{Listener: l}
	defer l.Close()
	go mail.serve()
	to := func(addr string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	scenarios, rows, bad := 0, 0, 0
	jobsSeen := map[string]int{}
	corpus(t, func(c scenario) {
		differ := func(what string, got, want any) {
			if bad++; bad <= 12 {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				i := 0
				for i < min(len(g), len(w)) && g[i] == w[i] {
					i++
				}
				t.Errorf("%s: %s\n go %s\n ts %s", c.Name, what, g[max(0, i-200):min(len(g), i+300)], w[max(0, i-200):min(len(w), i+300)])
			}
		}
		if _, err := owner.Exec(ctx, "TRUNCATE store CASCADE; DELETE FROM admin_user WHERE id::text LIKE '00000000-0000-4000-8000-%'"); err != nil {
			t.Fatal(err)
		}
		for _, sql := range c.Seed {
			if _, err := owner.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v\n%s", c.Name, err, sql)
			}
		}
		apple.answers, apple.sent, apple.keys = c.Answers, []sent{}, nil
		for k := range c.Answers {
			apple.keys = append(apple.keys, k)
		}
		slices.SortFunc(apple.keys, func(a, b string) int { // the most particular first, as the generator lists them
			order := []string{"?query=", "query/lists", "subscribers/12", "api/subscribers"}
			return slices.Index(order, a) - slices.Index(order, b)
		})
		mail.mu.Lock()
		mail.script, mail.mails = c.SMTP, []*letter{}
		mail.mu.Unlock()
		env := map[string]string{"NODE_ENV": "test", "DATABASE_URL": app, "RATE_LIMIT_BACKEND": "memory", "STOREFRONT_URL": "https://default.example.com", "SMTP_FROM": "orders@default.example.com", "ADMIN_SESSION_IDLE_HOURS": "12",
			"SMTP_HOST": "127.0.0.1", "SMTP_PORT": "2525", "SMTP_USER": "relay", "SMTP_PASS": "pässword", "FORBIDDEN_SENDER_DOMAINS": "bad.example", "APNS_KEY_P8": key, "APNS_KEY_ID": "KID", "APNS_TEAM_ID": "TEAM", "APNS_BUNDLE_ID": "com.example.app",
			"OPENAI_CAPI_PIXEL_ID": "px 1", "OPENAI_CAPI_KEY": "k", "OPENAI_CAPI_VALIDATE_ONLY": map[bool]string{true: "1", false: "0"}[c.Opts.ValidateOnly]}
		for _, k := range c.Env {
			delete(env, k)
		}
		if slices.Contains(c.Env, "SMTP_ENABLED") {
			env["SMTP_ENABLED"] = "false"
		}
		cfg, err := config.FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
		if err != nil {
			t.Fatal(err)
		}
		mailer, err := delivery.NewMailer(delivery.MailConfigFromLookup(cfg.Lookup, cfg.MailFrom), db, secrets.Key{}, quiet, delivery.Hooks{Dial: to(l.Addr().String())})
		if err != nil {
			t.Fatal(err)
		}
		sweep, reap := sweeper(t, db, func(slug string) { apple.take(sent{URL: "stock:" + slug, Headers: map[string]string{}}) }), &jobs.Reaper{DB: db, Log: quiet}
		retention := 1.0
		sweep.Lifecycle = cart.Lifecycle{AbandonAfterHours: float64(cfg.CartAbandonHours), TTLDays: float64(cfg.CartTTLDays), RetentionDays: &retention}
		got, ran := map[string]any{}, time.Now().UnixMilli()
		n := func(name string, v int64) { got[name] = float64(v) }
		switch c.Job {
		case "emails":
			var a, b int
			a, b, err = (&delivery.Emails{DB: db, Mailer: mailer, Log: quiet, Limit: c.Opts.Limit}).Pass(ctx)
			n("sent", int64(a))
			n("failed", int64(b))
		case "webhooks":
			var a, b int
			a, b, err = (&delivery.Webhooks{DB: db, Send: apple, Log: quiet, Limit: c.Opts.Limit}).Pass(ctx)
			n("delivered", int64(a))
			n("failed", int64(b))
		case "push":
			pool := appleServer.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			p, e := delivery.NewPushes(db, delivery.PushConfigFromLookup(cfg.Lookup, 12), quiet, delivery.Hooks{Dial: to(appleServer.Listener.Addr().String()), Roots: pool, Name: "example.com"})
			if e != nil {
				t.Fatal(e)
			}
			_, _, _, err = p.Pass(ctx)
			c.Result = got
		case "lists":
			var a, b, d int
			a, b, d, err = (&delivery.Subscribers{DB: db, Send: apple, Log: quiet, Limit: c.Opts.Limit}).Pass(ctx)
			n("synced", int64(a))
			n("suppressed", int64(b))
			n("failed", int64(d))
			delete(c.Result, "skipped")
		case "ads":
			pool := openaiServer.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			p, e := delivery.NewAds(db, delivery.AdsConfigFromLookup(cfg.Lookup, cfg.StorefrontURL), quiet, delivery.Hooks{Dial: to(openaiServer.Listener.Addr().String()), Roots: pool, Name: "example.com"})
			if e != nil {
				t.Fatal(e)
			}
			_, _, _, err = p.Pass(ctx)
			c.Result = got
			for i := range c.Sent {
				c.Sent[i].Headers["authorization"] = strings.TrimSpace(c.Sent[i].Headers["authorization"])
			}
		case "stale":
			var a int
			var b int64
			a, b, err = sweep.ReleaseStale(ctx, c.Opts.Apply, time.Duration(c.Opts.TTLMin)*time.Minute)
			n("orders", int64(a))
			n("released", b)
			delete(c.Result, "skipped")
		case "trash":
			var a, b int
			a, b, err = sweep.TrashAbandoned(ctx, c.Opts.Apply, c.Opts.Minutes)
			n("trashed", int64(a))
			n("skipped", int64(b))
		case "purge":
			var a, b int
			a, b, err = sweep.PurgeCancelled(ctx, nil, c.Opts.Hours)
			n("purged", int64(a))
			n("skipped", int64(b))
		case "holds":
			var r jobs.Reservations
			r, err = sweep.ReleaseReservations(ctx)
			got = map[string]any{"orders": float64(r.Orders), "released": float64(r.Released), "deferred": float64(r.Deferred), "skipped": float64(r.Skipped), "errors": float64(r.Errors)}
		case "carts":
			var a int
			var b int64
			if a, err = sweep.AbandonCarts(ctx); err == nil {
				b, err = sweep.DeleteCarts(ctx)
			}
			n("abandoned", int64(a))
			n("deleted", b)
		case "stuck":
			var a int64
			a, err = reap.StuckWebhooks(ctx, c.Opts.Apply, c.Opts.GraceMin)
			n("reset", a)
		case "events":
			var a int64
			a, err = reap.ProcessedEvents(ctx, c.Opts.Apply, c.Opts.RetentionDays)
			n("deleted", a)
		case "sessions":
			var a int64
			a, err = reap.Sessions(ctx, c.Opts.Apply)
			n("deleted", a)
		case "outboxes":
			var a int64
			a, err = reap.Outboxes(ctx, c.Opts.Apply)
			n("deleted", a)
		case "steps":
			err = reap.SignInSteps(ctx)
		default:
			t.Fatalf("unknown job %q", c.Job)
		}
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		for i := range apple.sent {
			apple.sent[i].Body = relative(apple.sent[i].Body, ran)
		}
		for i := range c.Sent {
			c.Sent[i].Body = relative(c.Sent[i].Body, c.At)
		}
		if !reflect.DeepEqual(got, c.Result) {
			differ("result", got, c.Result)
		}
		bySent := func(a, b sent) int { return strings.Compare(a.URL+a.Method+a.Body, b.URL+b.Method+b.Body) }
		slices.SortFunc(apple.sent, bySent)
		slices.SortFunc(c.Sent, bySent)
		if !reflect.DeepEqual(apple.sent, c.Sent) {
			differ("sent", apple.sent, c.Sent)
		}
		mail.mu.Lock()
		got2 := make([]letter, len(mail.mails))
		for i, m := range mail.mails {
			got2[i] = letter{m.Commands, stable(m.Data)}
		}
		mail.mu.Unlock()
		for i := range c.Mails {
			c.Mails[i].Data = stable(c.Mails[i].Data)
		}
		if !reflect.DeepEqual(got2, c.Mails) {
			differ("mail", got2, c.Mails)
		}
		for i, sql := range c.Dump {
			var raw string
			if err := owner.QueryRow(ctx, sql).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var a, b []any
			if json.Unmarshal([]byte(relative(raw, ran)), &a) != nil || json.Unmarshal([]byte(relative(string(c.Rows[i]), c.At)), &b) != nil {
				t.Fatal("rows are not JSON")
			}
			rows += len(b)
			if !reflect.DeepEqual(a, b) {
				differ("rows of "+sql[strings.LastIndex(sql, "FROM"):], a, b)
			}
		}
		scenarios++
		jobsSeen[c.Job]++
	})
	t.Logf("%d scenarios, %d rows compared, %d mismatches: %v", scenarios, rows, bad, jobsSeen)
	if len(jobsSeen) != 15 {
		t.Errorf("only %d jobs are in the corpus", len(jobsSeen))
	}
}

// stripe stands for payments: a store says in its settings whether intents can exist.
type stripe struct{}

func (stripe) StripeDiscoverable(_ context.Context, _ string, config json.RawMessage) bool {
	var c struct{ Discover bool }
	_ = json.Unmarshal(config, &c)
	return c.Discover
}
func (stripe) DiscoverStaleUntracked(context.Context, string, json.RawMessage, time.Time, time.Time, int) (s payments.SweepStats, err error) {
	return s, nil
}
func (stripe) SweepStaleIntents(context.Context, string, time.Time, time.Time, int) (s payments.SweepStats, err error) {
	return s, nil
}
func (stripe) SweepBalanceIntents(context.Context, string, time.Time, int) (s payments.SweepStats, err error) {
	return s, nil
}
func (stripe) SweepOrphanPreMints(context.Context, string, time.Time, int) (s payments.SweepStats, err error) {
	return s, nil
}

func sweeper(t *testing.T, db *tenancy.DB, changed func(string)) *jobs.Sweeper {
	t.Helper()
	locker := locks.New(db)
	credits := credit.New(locker, quiet)
	holds, err := reservation.New(db, locker, credits.ReleaseCancelledOrder, quiet)
	if err != nil {
		t.Fatal(err)
	}
	points := loyalty.New(locker, func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil })
	return &jobs.Sweeper{DB: db, Log: quiet, Locker: locker, Cart: &cart.Service{Deps: cart.Deps{DB: db, Locker: locker, Loyalty: points, Reservations: holds}}, Payments: stripe{}, Reservations: holds, StockChanged: changed}
}

func newKey(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b}))
}

var unstable = regexp.MustCompile(`--_NmP-[0-9a-f]{16}|<[0-9a-f-]{36}@|Date: [^\r]+`)

// stable replaces what every message has for itself.
func stable(data string) string {
	b, _ := base64.StdEncoding.DecodeString(data)
	return unstable.ReplaceAllString(string(b), "*")
}

var clock = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z|"timestamp_ms":\d+`)

// relative writes times near base as minutes from it.
func relative(s string, base int64) string {
	return clock.ReplaceAllStringFunc(s, func(m string) string {
		var ms int64
		if n, ok := strings.CutPrefix(m, `"timestamp_ms":`); ok {
			ms, _ = strconv.ParseInt(n, 10, 64)
		} else if t, err := time.Parse(time.RFC3339, m); err == nil {
			ms = t.UnixMilli()
		}
		if d := ms - base; d < 40*86_400_000 && d > -40*86_400_000 {
			at := "at " + strconv.FormatInt(int64(math.Floor(float64(d+30_000)/60_000)), 10)
			if m[0] == '"' {
				return `"timestamp_ms":"` + at + `"`
			}
			return at
		}
		return m
	})
}
