package edge

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

// Listeners are the public addresses of an edge with TLS. The zero value has none.
type Listeners struct {
	servers []*http.Server
	sockets []net.Listener
	log     *slog.Logger
}

// Addresses the public side listens on; a test takes free ports instead.
var plainAddr, secureAddr = ":80", ":443"

// Listen opens the public addresses. Certificates are obtained at the first visit of each of the configured names, for no other
// name, and renewed by themselves; plain HTTP only answers the certificate authority and sends visitors to HTTPS.
func Listen(cfg Config, h http.Handler, log *slog.Logger) (*Listeners, error) {
	manager := &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: autocert.DirCache(cfg.CertDir), HostPolicy: autocert.HostWhitelist(cfg.hosts()...), Email: cfg.Email}
	if cfg.Directory != "" {
		manager.Client = &acme.Client{DirectoryURL: cfg.Directory}
	}
	secure := manager.TLSConfig()
	secure.GetCertificate = explain(manager.GetCertificate, cfg.hosts(), log)
	secure.MinVersion = tls.VersionTLS12
	l := &Listeners{log: log}
	open := func(addr string, handler http.Handler, wrap func(net.Listener) net.Listener) error {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			l.close()
			return fmt.Errorf("opening %s: %w", addr, err)
		}
		l.sockets = append(l.sockets, wrap(ln))
		l.servers = append(l.servers, &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
			ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug)}) // scanners' broken handshakes are not news
		return nil
	}
	if err := open(plainAddr, manager.HTTPHandler(redirect(cfg)), func(ln net.Listener) net.Listener { return ln }); err != nil {
		return nil, err
	}
	if err := open(secureAddr, h, func(ln net.Listener) net.Listener { return tls.NewListener(ln, secure) }); err != nil {
		return nil, err
	}
	log.Info("public addresses open", "domain", cfg.Domain, "storefronts", cfg.Storefronts)
	return l, nil
}

// explain logs why one of the configured names has no certificate, once a minute for each: the visitor only sees a broken
// connection, and the owner has nothing else to go by.
func explain(get func(*tls.ClientHelloInfo) (*tls.Certificate, error), hosts []string, log *slog.Logger) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var mu sync.Mutex
	last := map[string]time.Time{}
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		cert, err := get(hello)
		if name := strings.ToLower(strings.TrimSuffix(hello.ServerName, ".")); err != nil && slices.Contains(hosts, name) {
			mu.Lock()
			due := time.Since(last[name]) > time.Minute
			if due {
				last[name] = time.Now()
			}
			mu.Unlock()
			if due {
				log.Error("no certificate", "domain", name, "err", err)
			}
		}
		return cert, err
	}
}

// redirect sends a visitor of one of the names to its HTTPS address.
func redirect(cfg Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		if name, ok := hostname(host); !ok || !slices.Contains(cfg.hosts(), name) {
			http.Error(w, "No such site.", http.StatusMisdirectedRequest)
			return
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

// Serve starts answering. A listener that stops by itself is reported on failed.
func (l *Listeners) Serve(failed chan<- error) {
	for i, s := range l.servers {
		go func() { failed <- s.Serve(l.sockets[i]) }()
	}
}

// Shutdown ends the public side: no new connection, and the requests in hand until ctx ends.
func (l *Listeners) Shutdown(ctx context.Context) error {
	var errs []error
	for _, s := range l.servers {
		if err := s.Shutdown(ctx); err != nil {
			errs = append(errs, err, s.Close())
		}
	}
	return errors.Join(errs...)
}

func (l *Listeners) close() {
	for _, s := range l.sockets {
		_ = s.Close()
	}
}
