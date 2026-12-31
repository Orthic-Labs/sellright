package delivery

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func certificate(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

// testRelay is a relay that knows TLS. before runs on each connection first; it may end it.
type testRelay struct {
	net.Listener
	cert     tls.Certificate
	implicit bool
	starttls string // the reply to STARTTLS; "" does not offer it
	before   func(net.Conn) bool

	mu    sync.Mutex
	lines []string // with whether TLS was on
	mails int
	conns int
}

func (m *testRelay) got() (string, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.lines, "|"), m.mails, m.conns
}

func (m *testRelay) serve() {
	for {
		c, err := m.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		m.conns++
		m.mu.Unlock()
		go m.talk(c)
	}
}

func (m *testRelay) talk(c net.Conn) {
	defer func() { c.Close() }()
	if m.before != nil && !m.before(c) {
		return
	}
	secure := false
	if m.implicit {
		t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{m.cert}})
		if t.Handshake() != nil {
			return
		}
		c, secure = t, true
	}
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say("220 hi")
	in, data := bufio.NewReader(c), false
	for {
		l, err := in.ReadString('\n')
		if err != nil {
			return
		}
		l = strings.TrimRight(l, "\r\n")
		if data {
			if l == "." {
				data = false
				m.mu.Lock()
				m.mails++
				m.mu.Unlock()
				say("250 queued")
			}
			continue
		}
		word, _, _ := strings.Cut(l, " ")
		m.mu.Lock()
		m.lines = append(m.lines, word+map[bool]string{true: "+tls"}[secure])
		m.mu.Unlock()
		switch word {
		case "EHLO":
			if m.starttls != "" && !secure {
				say("250-x\r\n250-STARTTLS\r\n250 AUTH PLAIN")
			} else {
				say("250-x\r\n250 AUTH PLAIN")
			}
		case "STARTTLS":
			say(m.starttls)
			if m.starttls[0] != '2' {
				continue
			}
			t := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{m.cert}})
			if t.Handshake() != nil {
				return
			}
			c, secure = t, true
			in = bufio.NewReader(c)
		case "AUTH":
			say("235 ok")
		case "DATA":
			say("354 go")
			data = true
		default:
			say("250 ok")
		}
	}
}

func startRelay(t *testing.T, m *testRelay) *testRelay {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m.Listener = l
	t.Cleanup(func() { l.Close() })
	go m.serve()
	return m
}

func (m *testRelay) hooks(roots *x509.CertPool) Hooks {
	return Hooks{Roots: roots, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, m.Addr().String())
	}}
}

var plainMail = Mail{To: "a@example.com", From: "b@example.com", Subject: "s", Text: "t"}

func TestTLS(t *testing.T) {
	cert, roots := certificate(t, "mail.example.com")
	injected := func(c net.Conn) bool { return true }
	for _, c := range []struct {
		name, host string
		port       int
		box        *testRelay
		roots      *x509.CertPool
		err, lines string
		mails      int
	}{
		{"STARTTLS", "mail.example.com", 587, &testRelay{starttls: "220 go"}, roots, "", "EHLO|STARTTLS|EHLO+tls|AUTH+tls|MAIL+tls|RCPT+tls|DATA+tls", 1},
		{"STARTTLS, other name", "mail2.example.com", 587, &testRelay{starttls: "220 go"}, roots, "Error initiating TLS - ", "EHLO|STARTTLS", 0},
		{"STARTTLS, unknown issuer", "mail.example.com", 587, &testRelay{starttls: "220 go"}, x509.NewCertPool(), "Error initiating TLS - ", "EHLO|STARTTLS", 0},
		{"STARTTLS refused", "mail.example.com", 587, &testRelay{starttls: "454 not now"}, roots, "Error upgrading connection with STARTTLS: 454 not now", "EHLO|STARTTLS", 0},
		// What comes with the reply came in the clear and must not be read as the relay's word afterwards.
		{"STARTTLS, smuggled", "mail.example.com", 587, &testRelay{starttls: "220 go\r\n250-evil\r\n250 AUTH LOGIN", before: injected}, roots, "", "", -1},
		{"implicit", "mail.example.com", 465, &testRelay{implicit: true}, roots, "", "EHLO+tls|AUTH+tls|MAIL+tls|RCPT+tls|DATA+tls", 1},
		{"implicit, other name", "other.example.com", 465, &testRelay{implicit: true}, roots, "tls: ", "", 0},
	} {
		c.box.cert = cert
		box := startRelay(t, c.box)
		m, err := NewMailer(MailConfig{Host: c.host, Port: c.port, User: "u", Pass: "p", From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(c.roots))
		if err != nil {
			t.Fatal(err)
		}
		err = m.Send(t.Context(), "", plainMail)
		lines, mails, _ := box.got()
		if c.mails < 0 { // delivered over TLS, or not at all; never on the word of the smuggled lines
			if strings.Contains(lines, "AUTH|") || strings.Contains(lines, "MAIL|") {
				t.Errorf("%s: %s", c.name, lines)
			}
			continue
		}
		if (err == nil) != (c.err == "") || err != nil && !strings.HasPrefix(err.Error(), c.err) || lines != c.lines || mails != c.mails {
			t.Errorf("%s: %v, %q, %d mails", c.name, err, lines, mails)
		}
	}
}

// The login and the links in the mails are for the relay alone. A relay that offers no encryption, or a network that hides the offer,
// gets neither. Only a relay on this machine may do without.
func TestNoLoginWithoutTLS(t *testing.T) {
	for _, c := range []struct {
		name, host, user string
		lines            string
		mails            int
	}{
		{"a login", "mail.example.com", "u", "EHLO", 0},
		{"no login", "mail.example.com", "", "EHLO|MAIL|RCPT|DATA", 1},
		{"on this machine", "localhost", "u", "EHLO|AUTH|MAIL|RCPT|DATA", 1},
		{"on this machine, by address", "127.0.0.1", "u", "EHLO|AUTH|MAIL|RCPT|DATA", 1},
		{"a name that only looks like it", "localhost.example.com", "u", "EHLO", 0},
	} {
		box := startRelay(t, &testRelay{})
		m, err := NewMailer(MailConfig{Host: c.host, Port: 587, User: c.user, Pass: "p", From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(nil))
		if err != nil {
			t.Fatal(err)
		}
		err = m.Send(t.Context(), "", plainMail)
		if lines, mails, _ := box.got(); lines != c.lines || mails != c.mails || (err == nil) != (c.mails == 1) || err != nil && !errors.Is(err, errInTheClear) {
			t.Errorf("%s: %v, %q, %d mails", c.name, err, lines, mails)
		}
	}
	// The settings page's test goes the same way, and says why.
	box := startRelay(t, &testRelay{})
	hooks := box.hooks(nil)
	hooks.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	m, err := NewMailer(MailConfig{Env: "test"}, nil, secrets.Key{}, quiet, hooks)
	if err != nil {
		t.Fatal(err)
	}
	err = m.Test(t.Context(), "relay.example.com", 587, false, "u@example.com", "p", "a@example.com")
	if lines, _, _ := box.got(); lines != "EHLO" || err == nil || !strings.Contains(err.Error(), "encryption") {
		t.Errorf("the settings page's test: %v, %q", err, lines)
	}
}

func TestSlowRelays(t *testing.T) {
	for name, c := range map[string]struct {
		before func(net.Conn) bool
		want   string
	}{
		"silent": {func(c net.Conn) bool { time.Sleep(3 * time.Second); return false }, "Greeting never received"},
		"trickles": {func(c net.Conn) bool {
			for range 40 {
				if _, err := io.WriteString(c, "2"); err != nil {
					return false
				}
				time.Sleep(50 * time.Millisecond)
			}
			return false
		}, "smtp_deadline_exceeded after 600ms"},
	} {
		box := startRelay(t, &testRelay{before: c.before})
		m, err := NewMailer(MailConfig{Host: "x", Port: 25, From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(nil))
		if err != nil {
			t.Fatal(err)
		}
		m.wire.connect, m.wire.silent, m.wire.deadline = 300*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond
		if name == "trickles" {
			m.wire.connect, m.wire.silent = 5*time.Second, 5*time.Second
		}
		if err := m.Send(t.Context(), "", plainMail); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.Addr().String()
	closed.Close()
	m, err := NewMailer(MailConfig{Host: "x", Port: 25, From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, Hooks{Dial: func(ctx context.Context, n, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, n, addr)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Send(t.Context(), "", plainMail); err == nil || err.Error() != "connect ECONNREFUSED "+addr {
		t.Errorf("refused: %v", err)
	}
}

// A store's own relay is refused wherever the name leads to this host's network, for every mail and not only at the save.
func TestStoreRelayStaysOutside(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "2")
	testdb.Reset(t)
	id := testdb.Store(t, owner, "relay", `{"email":{"smtp":{"preset":"custom","host":"Mail.Shop.example","port":587,"secure":false,"user":"u","from":"own@shop.example"}}}`)
	key, err := secrets.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	cert, roots := certificate(t, "mail.shop.example")
	box := startRelay(t, &testRelay{starttls: "220 go", cert: cert})
	hooks := box.hooks(roots)
	answer := []netip.Addr{netip.MustParseAddr("93.184.216.34")}
	var asked []string
	hooks.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		asked = append(asked, host)
		if answer == nil {
			return nil, errors.New("no such host")
		}
		return answer, nil
	}
	var dialed []string
	dial := hooks.Dial
	hooks.Dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		dialed = append(dialed, a)
		return dial(ctx, n, a)
	}
	m, err := NewMailer(MailConfig{From: "deploy@example.com", Env: "test", SelfIPs: "8.8.4.4"}, db, key, quiet, hooks)
	if err != nil {
		t.Fatal(err)
	}
	m.key = key
	send := func() error {
		return m.Send(t.Context(), id, Mail{To: "a@example.com", From: "deploy@example.com", Subject: "s", Text: "t"})
	}
	if err := send(); err == nil || !strings.HasPrefix(err.Error(), "Missing credentials") {
		t.Errorf("no password saved: %v", err)
	}
	if err := owner.QueryRow(t.Context(), "UPDATE store SET config = config #- '{email,smtp,user}' WHERE id = $1 RETURNING id::text", id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	m.Forget(id)
	if err := send(); err != nil || dialed[len(dialed)-1] != "93.184.216.34:587" || asked[0] != "mail.shop.example" {
		t.Errorf("%v, dialed %v, asked %v", err, dialed, asked)
	}
	if a := m.relays[id]; a.from != "own@shop.example" {
		t.Errorf("sender %q", a.from)
	}
	_, _, before := box.got()
	for _, bad := range []string{"127.0.0.1", "10.0.0.5", "169.254.169.254", "::1", "fd00::1", "::ffff:192.168.1.1", "8.8.4.4"} {
		answer = []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr(bad)}
		if err := send(); !errors.Is(err, errDestination) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	answer = nil
	if err := send(); !errors.Is(err, errUnresolved) {
		t.Errorf("unresolved: %v", err)
	}
	answer = []netip.Addr{netip.MustParseAddr("93.184.216.34")}
	for host, want := range map[string]error{"127.0.0.1": errHost, "localhost": errHost, "db.internal": errHost, "printer.local": errHost, "-x.example": errHost, "ok.example": errPort} {
		if err := m.Test(t.Context(), host, 5432, false, "", "", "a@example.com"); !errors.Is(err, want) {
			t.Errorf("%s: %v", host, err)
		}
	}
	if _, _, after := box.got(); after != before {
		t.Errorf("%d connections were made to refused addresses", after-before)
	}
	if _, err := NewMailer(MailConfig{Env: "production"}, nil, secrets.Key{}, quiet, hooks); err == nil {
		t.Error("network hooks work outside tests")
	}
}

// Webhook receivers check the signature as docs tell them to: HMAC-SHA256 of the raw body, in hex.
func TestWebhookSignature(t *testing.T) {
	body, err := webhookBody("id-1", "order.paid", `{"b": 1.0, "a": "é", "10": null, "9": [1e3]}`)
	if err != nil || string(body) != `{"id":"id-1","topic":"order.paid","payload":{"9":[1000],"10":null,"b":1,"a":"é"}}` {
		t.Errorf("%s, %v", body, err)
	}
	if got := signature("whsec", []byte("hello")); got != "bbdb60c6d3c3026568e921e91f6bac1813c06ac8c9317a997c4b67c067f47048" { // from node:crypto
		t.Error(got)
	}
}

// Two workers on one outbox send every mail once; a worker told to stop gives back what it had not begun.
func TestEmailsOnce(t *testing.T) {
	owner, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	id := testdb.Store(t, owner, "once", "{}")
	const n = 60
	if _, err := owner.Exec(ctx, `INSERT INTO email_outbox (store_id, kind, recipient, payload) SELECT $1, 'k', 'a@example.com', jsonb_build_object('to', 'a' || i || '@example.com', 'from', 'b@example.com', 'subject', 's', 'text', 't', 'html', '') FROM generate_series(1, 60) i`, id); err != nil {
		t.Fatal(err)
	}
	box := startRelay(t, &testRelay{})
	worker := func() *Emails {
		m, err := NewMailer(MailConfig{Host: "x", Port: 25, From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(nil))
		if err != nil {
			t.Fatal(err)
		}
		return &Emails{DB: testdb.Open(t, "2"), Mailer: m, Log: quiet, Limit: 20}
	}
	stopped, cancel := context.WithCancel(ctx)
	first := worker()
	done := make(chan error, 1)
	go func() { _, _, err := first.Pass(stopped); done <- err }()
	for {
		if _, mails, _ := box.got(); mails > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var held, tried int
	if err := owner.QueryRow(ctx, "SELECT count(*) FILTER (WHERE status = 'processing'), count(*) FILTER (WHERE attempts > 0) FROM email_outbox").Scan(&held, &tried); err != nil {
		t.Fatal(err)
	}
	if _, mails, _ := box.got(); held != 0 || tried != mails || mails == n {
		t.Errorf("after the stop: %d still held, %d tried, %d sent", held, tried, mails)
	}
	var all sync.WaitGroup
	for range 3 {
		w := worker()
		all.Go(func() {
			for {
				sent, _, err := w.Pass(tenancy.JobScope(ctx))
				if err != nil {
					t.Error(err)
				}
				if sent == 0 {
					return
				}
			}
		})
	}
	all.Wait()
	var left int
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM email_outbox WHERE status <> 'sent' OR attempts <> 1").Scan(&left); err != nil {
		t.Fatal(err)
	}
	if _, mails, _ := box.got(); mails != n || left != 0 {
		t.Errorf("%d mails of %d, %d rows not sent once", mails, n, left)
	}
}

// A queue longer than one batch goes out in one run, and one that a refusing relay keeps full does not hold it (#563).
func TestEmailsDrain(t *testing.T) {
	owner, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	for _, slug := range []string{"long", "short"} {
		id := testdb.Store(t, owner, slug, "{}")
		n := map[string]int{"long": 45, "short": 3}[slug]
		if _, err := owner.Exec(ctx, `INSERT INTO email_outbox (store_id, kind, recipient, payload) SELECT $1, 'k', 'a@example.com', '{"to":"a@example.com","from":"b@example.com","subject":"s","text":"t","html":""}' FROM generate_series(1, $2::int)`, id, n); err != nil {
			t.Fatal(err)
		}
	}
	for _, refuse := range []bool{true, false} {
		box := startRelay(t, &testRelay{before: func(net.Conn) bool { return !refuse }})
		m, err := NewMailer(MailConfig{Host: "x", Port: 25, From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(nil))
		if err != nil {
			t.Fatal(err)
		}
		sent, _, err := (&Emails{DB: testdb.Open(t, "2"), Mailer: m, Log: quiet, Limit: 10}).Drain(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var tried, left int
		if err := owner.QueryRow(ctx, "SELECT max(attempts), count(*) FILTER (WHERE status <> 'sent') FROM email_outbox").Scan(&tried, &left); err != nil {
			t.Fatal(err)
		}
		if refuse && (sent != 0 || tried != 1 || left != 48) || !refuse && (sent != 48 || left != 0) {
			t.Errorf("refuse %v: %d sent, %d left, tried up to %d times", refuse, sent, left, tried)
		}
		if _, err := owner.Exec(ctx, "UPDATE email_outbox SET next_attempt_at = now()"); err != nil {
			t.Fatal(err)
		}
	}
}

// While one mail hangs, the claims of the rest of its batch can run out. A mail that another worker has taken since is
// that worker's to send (#511).
func TestEmailTakenMeanwhile(t *testing.T) {
	owner, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	id := testdb.Store(t, owner, "taken", "{}")
	if _, err := owner.Exec(ctx, `INSERT INTO email_outbox (store_id, kind, recipient, payload) SELECT $1, 'k', 'a@example.com', '{"to":"a@example.com","from":"b@example.com","subject":"s","text":"t","html":""}' FROM generate_series(1, 3)`, id); err != nil {
		t.Fatal(err)
	}
	box := startRelay(t, &testRelay{before: func(net.Conn) bool {
		_, err := owner.Exec(ctx, `UPDATE email_outbox SET attempts = attempts + 1 WHERE status = 'processing' AND id <> (SELECT id FROM email_outbox WHERE status = 'processing' ORDER BY updated_at DESC LIMIT 1)`)
		return err == nil
	}})
	m, err := NewMailer(MailConfig{Host: "x", Port: 25, From: "x@example.com", Env: "test"}, nil, secrets.Key{}, quiet, box.hooks(nil))
	if err != nil {
		t.Fatal(err)
	}
	sent, _, err := (&Emails{DB: testdb.Open(t, "2"), Mailer: m, Log: quiet}).Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var theirs int
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM email_outbox WHERE status = 'processing' AND attempts = 2").Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	if _, mails, _ := box.got(); mails != 1 || sent != 1 || theirs != 2 {
		t.Errorf("%d mails left, %d counted, %d rows are the other worker's", mails, sent, theirs)
	}
}
