package delivery

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // CRAM-MD5 is what some relays still ask for
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// The limits bound every phase, and sendDeadline the whole of it. A message cut off at a limit may have been taken by the
// relay: SMTP cannot tell. It counts as failed, because a rare second copy is better than a lost one.
const (
	connectTimeout = 10 * time.Second // from the lookup to the end of STARTTLS
	socketTimeout  = 20 * time.Second // silence
	sendDeadline   = 45 * time.Second
	maxReply       = 1 << 20
)

// relay is one SMTP account.
type relay struct {
	host     string
	port     int
	implicit bool // TLS from the first byte; otherwise STARTTLS, which a relay with a login must offer
	user     string
	pass     secrets.Secret
	pinned   netip.Addr // when valid, the only address to connect to; the certificate is still checked for host
}

// onThisMachine reports a relay that no network lies in front of. Only the deployment can name one: a store's own is always pinned.
func (r relay) onThisMachine() bool {
	ip, err := netip.ParseAddr(r.host)
	return !r.pinned.IsValid() && (r.host == "localhost" || err == nil && ip.Unmap().IsLoopback())
}

// wire is how relays are reached. Tests replace the parts.
type wire struct {
	dial            func(ctx context.Context, network, address string) (net.Conn, error)
	roots           *x509.CertPool
	connect, silent time.Duration
	deadline        time.Duration
}

type session struct {
	conn       net.Conn
	r          *bufio.Reader
	secure     bool
	extensions string // the EHLO reply
	allowsAuth bool
	silent     time.Duration
	setup      time.Time // until the session is set up, nothing may last past this
}

var errClosed = errors.New("Connection closed unexpectedly")

// errInTheClear is a relay with a login that offers no encryption.
var errInTheClear = errors.New("The mail server offers no encryption, so the login was not sent")

func (w wire) send(ctx context.Context, r relay, m *composed) error {
	ctx, cancel := context.WithTimeoutCause(ctx, w.deadline, fmt.Errorf("smtp_deadline_exceeded after %dms", w.deadline.Milliseconds()))
	defer cancel()
	err := w.exchange(ctx, r, m)
	if err != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

func (w wire) exchange(ctx context.Context, r relay, m *composed) error {
	s := &session{silent: w.silent, setup: time.Now().Add(w.connect)}
	addr := net.JoinHostPort(r.host, strconv.Itoa(r.port))
	if r.pinned.IsValid() {
		addr = net.JoinHostPort(r.pinned.String(), strconv.Itoa(r.port))
	}
	dialing, cancel := context.WithDeadline(ctx, s.setup)
	conn, err := w.dial(dialing, "tcp", addr)
	cancel()
	if err != nil {
		return dialError(err)
	}
	defer func() { conn.Close() }()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	s.use(conn)
	secured := &tls.Config{ServerName: r.host, RootCAs: w.roots, MinVersion: tls.VersionTLS12}
	if r.implicit {
		if err := s.encrypt(secured); err != nil {
			return err
		}
		s.secure = true
	}
	greeting, err := s.reply("Greeting never received")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(greeting, "220") {
		return fmt.Errorf("Invalid greeting. response=%s: %s", greeting, greeting)
	}
	if err := s.hello(); err != nil {
		return err
	}
	if !s.secure && offers(s.extensions, "STARTTLS") {
		reply, err := s.command("STARTTLS")
		if err != nil {
			return err
		}
		if reply[0] != '2' {
			return fmt.Errorf("Error upgrading connection with STARTTLS: %s", reply)
		}
		if s.r.Buffered() > 0 { // sent in the clear before the handshake: it could come from anybody
			s.r.Reset(conn)
		}
		if err := s.encrypt(secured); err != nil {
			return fmt.Errorf("Error initiating TLS - %w", err)
		}
		s.secure = true
		if err := s.hello(); err != nil {
			return err
		}
	}
	s.setup = time.Time{}
	if r.user != "" && !s.secure && !r.onThisMachine() {
		return errInTheClear // whoever sits between could have removed the offer
	}
	if r.user != "" && s.allowsAuth {
		if err := s.login(r.user, r.pass); err != nil {
			return err
		}
	}
	return s.deliver(m)
}

func (s *session) use(c net.Conn) { s.conn, s.r = c, bufio.NewReader(c) }

func (s *session) encrypt(c *tls.Config) error {
	t := tls.Client(s.conn, c)
	_ = t.SetDeadline(s.setup)
	if err := t.Handshake(); err != nil {
		if timedOut(err) {
			return errors.New("TLS handshake timed out")
		}
		return err
	}
	s.use(t)
	return nil
}

func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// limit sets the deadline of the next read or write.
func (s *session) limit() {
	at := time.Now().Add(s.silent)
	if !s.setup.IsZero() && s.setup.Before(at) {
		at = s.setup
	}
	_ = s.conn.SetDeadline(at)
}

// reply reads one complete reply, its lines joined by "\n". late is the error for a relay that says nothing.
func (s *session) reply(late string) (string, error) {
	var out []string
	size := 0
	for {
		s.limit()
		line, err := s.r.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			if timedOut(err) {
				return "", errors.New(late)
			}
			return "", errClosed
		}
		if size += len(line); size > maxReply || errors.Is(err, bufio.ErrBufferFull) {
			return "", errors.New("Server response exceeds maximum allowed size")
		}
		text := strings.TrimRight(string(line), "\r\n")
		if len(out) == 0 && strings.TrimSpace(text) == "" {
			continue
		}
		out = append(out, text)
		if len(text) < 4 || text[3] != '-' || !digits(text[:3]) {
			return strings.Join(out, "\n"), nil
		}
	}
}

func digits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (s *session) command(line string) (string, error) {
	s.limit()
	if _, err := s.conn.Write([]byte(line + "\r\n")); err != nil {
		if timedOut(err) {
			return "", errors.New("Timeout")
		}
		return "", errClosed
	}
	return s.reply("Timeout")
}

func (s *session) hello() error {
	name, _ := os.Hostname()
	if ip, err := netip.ParseAddr(name); err == nil && ip.Is4() {
		name = "[" + name + "]"
	} else if !strings.Contains(name, ".") {
		name = "[127.0.0.1]"
	}
	reply, err := s.command("EHLO " + name)
	switch {
	case err != nil:
		return err
	case strings.HasPrefix(reply, "421"):
		return fmt.Errorf("Server terminates connection. response=%s: %s", reply, reply)
	case reply[0] == '2':
		s.extensions, s.allowsAuth = reply, offers(reply, "AUTH")
		return nil
	}
	if reply, err = s.command("HELO " + name); err != nil {
		return err
	}
	if reply[0] != '2' {
		return fmt.Errorf("Invalid HELO. response=%s: %s", reply, reply)
	}
	s.extensions, s.allowsAuth = "", true
	return nil
}

func offers(reply, extension string) bool {
	for i, l := range strings.Split(reply, "\n") {
		if i == 0 || len(l) < 4 {
			continue
		}
		if word, _, _ := strings.Cut(strings.ReplaceAll(strings.ToUpper(l[4:]), "=", " "), " "); word == extension {
			return true
		}
	}
	return false
}

func (s *session) mechanisms() (out []string) {
	for i, l := range strings.Split(s.extensions, "\n") {
		if i == 0 || len(l) < 4 {
			continue
		}
		if words := strings.Fields(strings.ReplaceAll(strings.ToUpper(l[4:]), "=", " ")); len(words) > 0 && words[0] == "AUTH" {
			out = append(out, words[1:]...)
		}
	}
	return out
}

func (s *session) login(user string, pass secrets.Secret) error {
	method, offered := "PLAIN", s.mechanisms()
	for _, m := range []string{"PLAIN", "LOGIN", "CRAM-MD5"} {
		if slices.Contains(offered, m) {
			method = m
			break
		}
	}
	if pass == "" {
		return fmt.Errorf("Missing credentials for %q", method)
	}
	encode := func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) }
	step := func(line, wants string) (string, error) {
		reply, err := s.command(line)
		if err == nil && !strings.HasPrefix(reply, "334") {
			err = fmt.Errorf("Invalid login sequence while waiting for %s: %s", wants, reply)
		}
		return reply, err
	}
	var reply string
	var err error
	switch method {
	case "LOGIN":
		if _, err = step("AUTH LOGIN", `"334 VXNlcm5hbWU6"`); err != nil {
			return err
		}
		if _, err = step(encode(user), `"334 UGFzc3dvcmQ6"`); err != nil {
			return err
		}
		reply, err = s.command(encode(pass.Reveal()))
	case "CRAM-MD5":
		if reply, err = step("AUTH CRAM-MD5", "server challenge string"); err != nil {
			return err
		}
		challenge, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(reply[3:]))
		mac := hmac.New(md5.New, []byte(pass.Reveal()))
		mac.Write(challenge)
		if reply, err = s.command(encode(user + " " + hex.EncodeToString(mac.Sum(nil)))); err == nil && !strings.HasPrefix(reply, "235") {
			return fmt.Errorf(`Invalid login sequence while waiting for "235": %s`, reply)
		}
	default:
		reply, err = s.command("AUTH PLAIN " + encode("\x00"+user+"\x00"+pass.Reveal()))
	}
	if err == nil && strings.HasPrefix(reply, "334") {
		reply, err = s.command("")
	}
	if err == nil && reply[0] != '2' {
		return fmt.Errorf("Invalid login: %s", reply)
	}
	return err
}

func (s *session) deliver(m *composed) error {
	from := "MAIL FROM:<" + m.from + ">"
	if !isASCII(m.from+m.to) && offers(s.extensions, "SMTPUTF8") {
		from += " SMTPUTF8"
	}
	reply, err := s.command(from)
	if err != nil {
		return err
	}
	if reply[0] != '2' {
		return fmt.Errorf("Mail command failed: %s", reply)
	}
	if reply, err = s.command("RCPT TO:<" + m.to + ">"); err != nil {
		return err
	}
	if reply[0] != '2' {
		return fmt.Errorf("Can't send mail - all recipients were rejected: %s", reply)
	}
	if reply, err = s.command("DATA"); err != nil {
		return err
	}
	if reply[0] != '2' && reply[0] != '3' {
		return fmt.Errorf("Data command failed: %s", reply)
	}
	for data := stuff(m.data); len(data) > 0; {
		n := min(len(data), 64<<10)
		s.limit()
		if _, err := s.conn.Write(data[:n]); err != nil {
			if timedOut(err) {
				return errors.New("Timeout")
			}
			return errClosed
		}
		data = data[n:]
	}
	if reply, err = s.reply("Timeout"); err != nil {
		return err
	}
	if reply[0] != '2' {
		return fmt.Errorf("Message failed: %s", reply)
	}
	return nil
}

// stuff ends every line with CRLF, doubles a dot at its start and adds the end mark. A lone CR counts as a line end: a relay
// that takes it for one would otherwise see the end of the message, and commands, inside a body.
func stuff(b []byte) []byte {
	var out bytes.Buffer
	prev := byte('\n')
	for i, c := range b {
		if i > 0 {
			prev = b[i-1]
		}
		switch {
		case prev == '\r' && c != '\n':
			out.WriteByte('\n')
			if c == '.' {
				out.WriteByte('.')
			}
		case c == '\n' && prev != '\r':
			out.WriteByte('\r')
		case c == '.' && prev == '\n':
			out.WriteByte('.')
		}
		out.WriteByte(c)
	}
	switch {
	case bytes.HasSuffix(b, []byte("\n")):
	case bytes.HasSuffix(b, []byte("\r")):
		out.WriteByte('\n')
	default:
		out.WriteString("\r\n")
	}
	out.WriteString(".\r\n")
	return out.Bytes()
}

// dialError words a failed connection as the source does; staff read it on the outbox row.
func dialError(err error) error {
	if timedOut(err) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("Connection timeout")
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return errors.New("queryA ENOTFOUND " + dns.Name)
		}
		return errors.New("queryA ESERVFAIL " + dns.Name)
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Addr != nil {
		for errno, name := range map[syscall.Errno]string{syscall.ECONNREFUSED: "ECONNREFUSED", syscall.EHOSTUNREACH: "EHOSTUNREACH", syscall.ENETUNREACH: "ENETUNREACH", syscall.ECONNRESET: "ECONNRESET"} {
			if errors.Is(err, errno) {
				return fmt.Errorf("connect %s %s", name, op.Addr)
			}
		}
	}
	return errors.New("the connection to the mail server failed")
}
