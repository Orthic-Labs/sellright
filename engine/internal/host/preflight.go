package host

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/edge"
)

// A finding of the preflight. warn is something that only the owner can judge, or that settles by itself; it does not fail.
const (
	pass = "pass"
	warn = "warn"
	fail = "fail"
	skip = "skip"
)

// probe is one line of the preflight. The areas are kept apart: machine and local are this server's own; dns, certificate and
// proxy depend on others, and a problem there says nothing about the local ports, nor the other way round.
type probe struct {
	Area   string `json:"area"` // machine, local, dns, certificate, proxy
	Name   string `json:"name"`
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"`
}

type preflightReport struct {
	Schema  int     `json:"schema"`
	OK      bool    `json:"ok"`
	Probes  []probe `json:"probes"`
	Problem string  `json:"problem,omitempty"` // why nothing could be looked at
}

// surroundings are what the preflight looks at; tests put others there.
type surroundings struct {
	machine  func(site) []probe
	portFree func(address string) error
	answers  func(ctx context.Context, address string, s site) error // asks one local port of an installed server, as the proxy would
	lookup   func(ctx context.Context, name string) ([]string, error)
	certDir  string
	now      time.Time
}

// preflight looks and changes nothing: before an installation at what it would need, afterwards at what is there.
func (h *Host) preflight(args []string) error {
	var s site
	noTLS, asJSON := false, false
	if _, err := h.flags("preflight", args, 0, func(f *flag.FlagSet) {
		f.StringVar(&s.domain, "domain", "", "the admin's domain; needed only before the installation")
		f.StringVar(&s.storefront, "storefront", "", "the storefront's domain")
		f.BoolVar(&noTLS, "no-tls", false, "a proxy in front does HTTPS")
		f.BoolVar(&asJSON, "json", false, "answer in JSON")
	}); err != nil {
		return err
	}
	s.tls = !noTLS
	certs := certDir
	there := isInstalled() == nil
	if there {
		if s.domain != "" || s.storefront != "" || noTLS {
			return errors.New("SellRight is installed: the preflight reads its settings; give no options but --json")
		}
		settings, err := read(settingsFile)
		if err != nil {
			return err
		}
		if s, certs, err = configured(settings); err != nil {
			return err
		}
	} else if err := h.askSite(&s, true); err != nil {
		return err
	}
	r := look(h.ctx, s, there, surroundings{machine: machine, portFree: portFree, answers: localAnswer, lookup: net.DefaultResolver.LookupHost, certDir: certs, now: time.Now()})
	if asJSON {
		if err := h.printJSON(r); err != nil {
			return err
		}
	} else {
		for _, p := range r.Probes {
			fmt.Fprintf(h.out, "%-4s  %-11s  %s", p.Result, p.Area, p.Name)
			if p.Detail != "" {
				fmt.Fprintf(h.out, ": %s", p.Detail)
			}
			fmt.Fprintln(h.out)
		}
	}
	if r.OK {
		return nil
	}
	if asJSON {
		return errReported
	}
	return errors.New("the preflight found something that must be put right first")
}

// quoted is a value that an error of the settings' reader repeats.
var quoted = regexp.MustCompile(`"(\\.|[^"\\])*"`)

// configured reads an installation's settings as the engine does when it starts: what it would refuse is refused here, and the
// names are in the engine's own form, under which it keeps the certificates. certs is the folder of those.
func configured(settings map[string]string) (s site, certs string, err error) {
	cfg, on, err := edge.ConfigFrom(func(name string) (string, bool) {
		v, set := settings[name]
		return v, set
	})
	if err != nil { // what the file holds is not repeated
		return site{}, "", fmt.Errorf("the settings in %s do not work: %s", settingsFile, quoted.ReplaceAllString(err.Error(), "its value"))
	}
	if !on {
		return site{}, "", errors.New("the settings in " + settingsFile + " name no SELLRIGHT_DOMAIN")
	}
	return site{domain: cfg.Domain, storefront: strings.Join(cfg.Storefronts, ","), tls: cfg.TLS}, cfg.CertDir, nil
}

func look(ctx context.Context, s site, there bool, around surroundings) preflightReport {
	probes := around.machine(s)
	for i := range probes { // the sizes are what an installation asks for; a shop that runs already is only told
		if there && probes[i].Result == fail && probes[i].Name != "system" {
			probes[i].Result = warn
		}
	}
	for _, address := range s.ports() {
		probes = append(probes, localPort(ctx, s, there, address, around))
	}
	names := s.names()
	for _, name := range names {
		probes = append(probes, dns(ctx, name, around.lookup))
	}
	switch {
	case !s.tls:
		probes = append(probes, probe{"certificate", "https", skip, "a proxy in front does HTTPS"},
			probe{"proxy", "https", warn, "not looked at from here: it must send " + strings.Join(names, " and ") + " to " + apiAddress + " and set Host, X-Real-IP and X-Forwarded-Proto itself"})
	case !there:
		probes = append(probes, probe{"certificate", "https", skip, "certificates come after the installation, once the domains lead to ports 80 and 443 here"})
	default:
		for _, name := range names {
			probes = append(probes, certificate(filepath.Join(around.certDir, name), name, around.now))
		}
	}
	r := preflightReport{Schema: answerSchema, OK: true, Probes: probes}
	for _, p := range probes {
		r.OK = r.OK && p.Result != fail
	}
	return r
}

// names are all the domains of the installation.
func (s site) names() []string {
	out := []string{s.domain}
	for name := range strings.SplitSeq(s.storefront, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func machine(s site) []probe {
	system := func() error { _, err := supported(); return err }()
	out := make([]probe, 0, 3)
	for _, x := range []struct {
		name string
		err  error
	}{{"system", system}, {"memory", memoryFor(s)}, {"disk", diskFree()}} {
		p := probe{Area: "machine", Name: x.name, Result: pass}
		if x.err != nil {
			p.Result, p.Detail = fail, x.err.Error()
		}
		out = append(out, p)
	}
	return out
}

// localPort looks at one port of this server: free before the installation, and answering afterwards.
func localPort(ctx context.Context, s site, there bool, address string, around surroundings) probe {
	_, port, _ := net.SplitHostPort(address)
	p := probe{Area: "local", Name: "port " + port, Result: pass, Detail: "free"}
	err := error(nil)
	if there {
		p.Detail = "answers"
		if strings.HasPrefix(address, ":") {
			address = "127.0.0.1" + address
		}
		err = around.answers(ctx, address, s)
	} else {
		err = around.portFree(address)
	}
	if err != nil {
		p.Result, p.Detail = fail, err.Error()
	}
	return p
}

// localAnswer proves that what listens on a port of an installed server is SellRight and is well, each port by what it is for.
// Names that were put into the settings and that the running engine does not know yet are found here too, on port 80 or, where a
// proxy does HTTPS, on the engine's own port. It does not ask port 443 for a certificate: that could make the engine order one.
func localAnswer(ctx context.Context, address string, s site) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch {
	case strings.HasSuffix(address, ":443"):
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err != nil {
			return err
		}
		return c.Close()
	case strings.HasSuffix(address, ":80"):
		return redirectsAll(ctx, address, s)
	case address == storefrontAddress:
		res, err := get(ctx, address, "/", firstName(s.storefront))
		if err == nil && !storefrontWorks(res) {
			err = errors.New("answers " + res.Status)
		}
		return err
	}
	// The engine: it and its database answer. Both of these answer in maintenance too, and under any name.
	for _, path := range []string{"/v1/health", "/v1/readyz"} {
		res, err := get(ctx, address, path, s.domain)
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			return errors.New("GET " + path + " answers " + res.Status)
		}
	}
	if s.tls {
		return nil // the names are served on ports 80 and 443; behind this one is the API alone
	}
	// Behind a proxy this port serves every name, and one that the engine does not know as the storefront's gets the admin.
	for _, name := range s.names() {
		res, err := get(ctx, address, "/", name)
		if err != nil {
			return err
		}
		switch admin := edge.IsAdmin(res.Header); {
		case admin && name != s.domain:
			return errors.New("shows the admin under " + name + ", which is a storefront domain; restart SellRight if the settings were changed")
		case !admin && name == s.domain:
			return errors.New("does not show the admin under " + name + "; restart SellRight if the settings were changed")
		}
	}
	return nil
}

func redirectsAll(ctx context.Context, address string, s site) error {
	for _, name := range s.names() {
		if err := redirects(ctx, address, name); err != nil {
			return err
		}
	}
	return nil
}

// redirects proves that plain HTTP sends a visitor of the domain to its HTTPS address, as the engine does.
func redirects(ctx context.Context, address, domain string) error {
	res, err := get(ctx, address, "/", domain)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusPermanentRedirect || res.Header.Get("Location") != "https://"+domain+"/" {
		return errors.New("answers " + res.Status + " and not the redirect to https://" + domain + "/; restart SellRight if the settings were changed")
	}
	return nil
}

// get is one request to a local port as the proxy would send it; nothing is followed and no body is read.
func get(ctx context.Context, address, path, domain string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		return nil, err
	}
	req.Host = domain
	req.Header.Set("X-Forwarded-Host", domain)
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	res.Body.Close()
	return res, nil
}

// dns says what a name leads to. It does not compare that with this server's own addresses: behind a CDN, a proxy or NAT they
// differ, and rightly so.
func dns(ctx context.Context, name string, lookup func(context.Context, string) ([]string, error)) probe {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found, err := lookup(ctx, name)
	if err != nil || len(found) == 0 {
		return probe{"dns", name, warn, "has no address yet; visitors and the certificate authority cannot find it"}
	}
	return probe{"dns", name, pass, "leads to " + some(found) + "; whether that ends at this server is not judged"}
}

// certificate reads the one that the engine keeps for a name. The file also holds its key, of which nothing is shown.
func certificate(path, name string, now time.Time) probe {
	p := probe{Area: "certificate", Name: name}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		p.Result, p.Detail = warn, "none yet; it comes by itself once the domain leads to ports 80 and 443 here"
		return p
	}
	if err != nil {
		p.Result, p.Detail = fail, "cannot be read"
		return p
	}
	for {
		var block *pem.Block
		if block, raw = pem.Decode(raw); block == nil {
			p.Result, p.Detail = fail, "cannot be read"
			return p
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			p.Result, p.Detail = fail, "cannot be read"
			return p
		}
		p.Result, p.Detail = pass, "valid until "+c.NotAfter.UTC().Format(time.DateOnly)
		if now.After(c.NotAfter) {
			p.Result, p.Detail = fail, "expired on "+c.NotAfter.UTC().Format(time.DateOnly)
		} else if c.VerifyHostname(name) != nil {
			p.Result, p.Detail = fail, "is for another name"
		}
		return p
	}
}

// some names the first few files of a list.
func some(names []string) string {
	const most = 5
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}
