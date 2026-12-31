// Package delivery takes messages out of the outboxes and sends them: e-mail, webhooks, push notifications, advertising
// events and mailing-list sign-ups. The code that decided on a message only wrote a row; this package owns the attempt, the
// wait before the next one and the point of giving up.
//
// Every channel is at least once. A claim is committed before the send and the outcome after it, and both are fenced by the
// attempt number, so two workers never send one attempt twice; but a process that dies between a send and its record sends
// again. Receivers can tell by the id in a webhook and an advertising event. A mail or a push may, rarely, arrive twice.
package delivery

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// MailConfig is the deployment's own relay. With a Host it serves every store.
type MailConfig struct {
	Off       bool // SMTP_ENABLED=false: no store sends anything
	On        bool // SMTP_ENABLED=true
	Host      string
	Port      int
	User      string
	Pass      secrets.Secret
	From      string // the sender of a store that has none
	Forbidden []string
	SelfIPs   string // OUTBOUND_SELF_IPS
	Env       string // NODE_ENV
}

// MailConfigFromLookup reads the settings. from is the resolved SMTP_FROM.
func MailConfigFromLookup(get func(string) (string, bool), from string) MailConfig {
	text := func(names ...string) string {
		for _, n := range names {
			if v, _ := get(n); v != "" {
				return v
			}
		}
		return ""
	}
	c := MailConfig{Off: text("SMTP_ENABLED") == "false", On: text("SMTP_ENABLED") == "true", Host: text("SMTP_HOST"), Port: 587, User: text("SMTP_USER", "GMAIL_USER"),
		Pass: secrets.Secret(text("SMTP_PASS", "EMAIL_PASS")), From: from, SelfIPs: text("OUTBOUND_SELF_IPS"), Env: text("NODE_ENV")}
	if c.Host == "" && c.User != "" {
		c.Host = "smtp.gmail.com"
	}
	if p, ok := jsnum.Number(text("SMTP_PORT")); ok && p >= 1 {
		c.Port = int(p)
	}
	for d := range strings.SplitSeq(text("FORBIDDEN_SENDER_DOMAINS"), ",") {
		if d = jsnum.Lower(jsnum.Trim(d)); d != "" && !slices.Contains(c.Forbidden, d) {
			c.Forbidden = append(c.Forbidden, d)
		}
	}
	return c
}

// Hooks replace the network in tests. They are refused unless NODE_ENV=test.
type Hooks struct {
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial   func(ctx context.Context, network, address string) (net.Conn, error)
	Roots  *x509.CertPool
	Name   string // the name the test server's certificate is for
}

func (h Hooks) set() bool {
	return h.Lookup != nil || h.Dial != nil || h.Roots != nil || h.Name != ""
}

// Mailer sends mail through the deployment's relay, or the store's own when there is none.
type Mailer struct {
	cfg  MailConfig
	db   *tenancy.DB
	key  secrets.Key
	log  *slog.Logger
	wire wire
	self map[netip.Addr]bool

	lookup func(ctx context.Context, host string) ([]netip.Addr, error)

	mu     sync.Mutex
	relays map[string]account
}

type account struct {
	relay relay
	from  string
	at    time.Time
}

// accountTTL is how long a store's relay settings are reused. "None" is never remembered, so mail works at once when
// somebody has just set it up.
const accountTTL = time.Minute

func NewMailer(cfg MailConfig, db *tenancy.DB, key secrets.Key, log *slog.Logger, h Hooks) (*Mailer, error) {
	if h.set() && cfg.Env != "test" {
		return nil, errors.New("delivery: network hooks are refused unless NODE_ENV=test")
	}
	m := &Mailer{cfg: cfg, db: db, key: key, log: log, relays: map[string]account{}, self: map[netip.Addr]bool{}, lookup: h.Lookup,
		wire: wire{dial: h.Dial, roots: h.Roots, connect: connectTimeout, silent: socketTimeout, deadline: sendDeadline}}
	if m.lookup == nil {
		m.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if m.wire.dial == nil {
		m.wire.dial = (&net.Dialer{KeepAlive: 10 * time.Second}).DialContext
	}
	for s := range strings.SplitSeq(cfg.SelfIPs, ",") {
		if ip, err := netip.ParseAddr(strings.TrimSpace(s)); err == nil {
			m.self[ip.Unmap()] = true
		}
	}
	return m, nil
}

// Forget drops what is remembered of a store's relay, after its settings changed.
func (m *Mailer) Forget(storeID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.relays, storeID)
}

// The reasons of a mail that was not tried.
var (
	ErrNotConfigured   = errors.New("smtp_not_configured")
	ErrForbiddenSender = errors.New("forbidden_sender_domain")
)

// Send sends one mail at once. storeID may be empty: then only the deployment's relay is used. An error is safe to store
// and to show to staff.
func (m *Mailer) Send(ctx context.Context, storeID string, mail Mail) error {
	a, err := m.account(ctx, storeID)
	if err != nil {
		return err
	}
	// A store's own account sends as the address it is authorised for, unless the mail names a sender of its own.
	if mail.From == "" || mail.From == m.cfg.From {
		mail.From = m.cfg.From
		if a != nil && a.from != "" {
			mail.From = a.from
		}
	}
	if m.forbidden(mail.From) {
		m.log.Error("email blocked: forbidden sender domain")
		return ErrForbiddenSender
	}
	if a == nil {
		return ErrNotConfigured
	}
	msg, err := compose(mail, time.Now(), randomHex)
	if err != nil {
		return err
	}
	return m.wire.send(ctx, a.relay, msg)
}

func (m *Mailer) forbidden(address string) bool {
	at := strings.LastIndexByte(address, '@')
	if at < 0 {
		return false
	}
	domain := jsnum.Lower(address[at+1:])
	return domain != "" && slices.ContainsFunc(m.cfg.Forbidden, func(d string) bool { return domain == d || strings.HasSuffix(domain, "."+d) })
}

func (m *Mailer) account(ctx context.Context, storeID string) (*account, error) {
	if m.cfg.Off {
		return nil, nil
	}
	if m.cfg.Host != "" || m.cfg.On {
		host := m.cfg.Host
		if host == "" {
			host = "localhost"
		}
		return &account{relay: relay{host: host, port: m.cfg.Port, implicit: m.cfg.Port == 465, user: m.cfg.User, pass: m.cfg.Pass}}, nil
	}
	if storeID == "" {
		return nil, nil
	}
	m.mu.Lock()
	a, ok := m.relays[storeID]
	m.mu.Unlock()
	if !ok || time.Since(a.at) >= accountTTL {
		found, err := m.load(ctx, storeID)
		if err != nil || found == nil {
			m.Forget(storeID)
			return nil, err
		}
		a = *found
		m.mu.Lock()
		m.relays[storeID] = a
		m.mu.Unlock()
	}
	// The address is checked for every mail, not only when the settings are saved: the owner of a name can point it at
	// this host's network at any time.
	var err error
	if a.relay.pinned, err = m.vet(ctx, a.relay.host, a.relay.port); err != nil {
		return nil, err
	}
	return &a, nil
}

var emailShape = regexp.MustCompile(`^[A-Za-z0-9_'+\-\.]*[A-Za-z0-9_+-]@([A-Za-z0-9][A-Za-z0-9\-]*\.)+[A-Za-z]{2,}$`)

func (m *Mailer) load(ctx context.Context, storeID string) (*account, error) {
	var a *account
	err := m.db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, "SELECT config->'email'->'smtp' FROM store WHERE id = $1", storeID).Scan(&raw); err != nil {
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}
		var c struct {
			Preset     *string
			Host       *string
			Port       *float64
			Secure     *bool
			User, From *string
		}
		if len(raw) == 0 || json.Unmarshal(raw, &c) != nil || c.Preset == nil || !slices.Contains([]string{"custom", "gmail", "ses", "postmark", "resend"}, *c.Preset) || c.Host == nil ||
			c.Port == nil || *c.Port <= 0 || *c.Port != float64(int(*c.Port)) || c.Secure == nil || c.From != nil && !emailShape.MatchString(*c.From) {
			return nil // half a configuration is none
		}
		a = &account{at: time.Now(), relay: relay{host: *c.Host, port: int(*c.Port), implicit: *c.Secure}}
		if c.From != nil {
			a.from = *c.From
		}
		found, err := secrets.Resolve(ctx, tx, m.key, secrets.Scope{Provider: secrets.SMTP, Mode: "default", Field: "authCredential"}, "")
		if err != nil {
			return err
		}
		if c.User != nil {
			a.relay.user, a.relay.pass = *c.User, found.Value
		}
		return nil
	})
	return a, err
}

var hostShape = regexp.MustCompile(`^[a-z0-9-]{1,63}(\.[a-z0-9-]{1,63})+$`)

// The rules for a relay a store owner names. Without them the settings page would scan this host's private network.
var (
	errHost        = errors.New("SMTP host must be a public DNS name")
	errPort        = errors.New("SMTP port must be one of 25, 465, 587, 2465, 2525, 2587")
	errUnresolved  = errors.New("SMTP host could not be resolved")
	errDestination = errors.New("SMTP host must not point to a private, local or internal address")
)

// vet returns the one address the connection may use.
func (m *Mailer) vet(ctx context.Context, host string, port int) (netip.Addr, error) {
	none := netip.Addr{}
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	_, isAddress := netip.ParseAddr(name)
	if isAddress == nil || len(name) > 253 || !hostShape.MatchString(name) || strings.HasSuffix(name, ".localhost") || strings.HasSuffix(name, ".local") || strings.HasSuffix(name, ".internal") {
		return none, errHost
	}
	for l := range strings.SplitSeq(name, ".") {
		if strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return none, errHost
		}
	}
	if !slices.Contains([]int{25, 465, 587, 2465, 2525, 2587}, port) {
		return none, errPort
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	ips, err := m.lookup(ctx, name)
	if err != nil || len(ips) == 0 {
		return none, errUnresolved
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return none, errDestination
	}
	for _, ip := range ips {
		if ip = ip.Unmap(); outbound.IsPrivateOrSpecial(ip.String()) || m.self[ip] {
			return none, errDestination
		}
		for _, o := range own {
			if n, ok := o.(*net.IPNet); ok && n.IP.Equal(net.IP(ip.AsSlice())) {
				return none, errDestination
			}
		}
	}
	return ips[0].Unmap(), nil
}

// Test sends the settings page's test mail through settings that are not saved yet. The answer names a kind of failure and
// never what the other side said: that text would tell an owner what listens at an address.
func (m *Mailer) Test(ctx context.Context, host string, port int, implicit bool, user string, pass secrets.Secret, to string) error {
	if host == "" || port == 0 {
		return errors.New("Host and port are required")
	}
	ip, err := m.vet(ctx, host, port)
	if err != nil {
		return err
	}
	from := user
	if from == "" {
		from = "test@sellright.local"
	}
	const text = "This is a test email from your SellRight store settings. If you received this, your SMTP settings work."
	msg, err := compose(Mail{To: to, From: from, Subject: "SellRight test email", Text: text, HTML: "<p>" + text + "</p>"}, time.Now(), randomHex)
	if err == nil {
		err = m.wire.send(ctx, relay{host: host, port: port, implicit: implicit, user: user, pass: pass, pinned: ip}, msg)
	}
	return failureKind(err)
}

func failureKind(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	for _, k := range [][2]string{
		{"Invalid login", "The SMTP server rejected the username or password"}, {"Missing credentials", "The SMTP server rejected the username or password"},
		{errInTheClear.Error(), "The SMTP server offers no encryption on this port, so the password was not sent"},
		{"Error initiating TLS", "Could not establish a secure (TLS) connection to the SMTP server"}, {"Error upgrading", "Could not establish a secure (TLS) connection to the SMTP server"},
		{"Mail command", "The SMTP server refused the sender or recipient address"}, {"Can't send mail", "The SMTP server refused the sender or recipient address"},
		{"Data command", "The SMTP server refused the sender or recipient address"}, {"Message failed", "The SMTP server refused the message"},
		{"Connection timeout", "The SMTP server did not respond in time"}, {"Greeting never", "The SMTP server did not respond in time"}, {"Timeout", "The SMTP server did not respond in time"},
	} {
		if strings.HasPrefix(s, k[0]) {
			return errors.New(k[1])
		}
	}
	return errors.New("Could not connect to the SMTP server — check the host, port and security settings")
}
