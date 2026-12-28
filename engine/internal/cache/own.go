package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The key an owner connected in the admin, as store_secret names it. The zone is in store.config, under ConfigKey.
const (
	ConfigKey   = "cloudflare"
	KeyProvider = secrets.Provider("cloudflare")
	KeyMode     = "default"
	KeyField    = "apiToken"
)

// link is how a purge reaches Cloudflare: with the server's settings, or with the zone the owner connected.
type link struct {
	token secrets.Secret
	zone  func(host string) string
	// An owner's zone holds the store's own address, which need not be the one that the server's settings name.
	from, to string
}

func (l *link) at(raw string) string {
	if rest, ok := strings.CutPrefix(raw, l.from); ok && l.to != "" && (rest == "" || rest[0] == '/') {
		return l.to + rest
	}
	return raw
}

// Managed reports whether the server's settings name a zone and a token for the store. They win over what an owner connects.
func (s *Service) Managed(slug string) bool { return s.Config.Configured(slug) }

// Configured reports whether purges of the store reach a zone.
func (s *Service) Configured(ctx context.Context, slug string) bool {
	l, err := s.link(ctx, slug)
	if err != nil {
		s.log.Error("the store's Cloudflare connection could not be read", "err", err, "storeSlug", slug)
	}
	return l != nil
}

// link is nil for a store without Cloudflare.
func (s *Service) link(ctx context.Context, slug string) (*link, error) {
	if s.Managed(slug) {
		return &link{token: s.token(slug), zone: func(host string) string {
			if z := lookup(s.ZoneByHost, host); z != "" {
				return z
			}
			return s.zone(slug)
		}}, nil
	}
	var id string
	var saved json.RawMessage
	err := s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, config->'"+ConfigKey+"' FROM store WHERE slug = $1", slug).Scan(&id, &saved)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	text := func(name string) string { t, _ := jsval.Text(jsval.Get(jsval.Parse(saved), name)); return t }
	zone, origin := text("zoneId"), text("address")
	if zone == "" || origin == "" {
		return nil, nil
	}
	var token secrets.Secret
	err = s.db.WithStore(ctx, id, func(ctx context.Context, tx *tenancy.Tx) error {
		token, err = s.SavedKey(ctx, tx)
		return err
	})
	if err != nil || token == "" {
		return nil, err
	}
	return &link{token: token, zone: func(string) string { return zone }, from: s.origin(slug), to: origin}, nil
}

// SavedKey opens the key of the transaction's store; "" is none.
func (s *Service) SavedKey(ctx context.Context, tx *tenancy.Tx) (secrets.Secret, error) {
	key, err := secrets.Resolve(ctx, tx, s.key, secrets.Scope{Provider: KeyProvider, Mode: KeyMode, Field: KeyField}, "")
	return key.Value, err
}

// Zone is the Cloudflare zone of a store's address.
type Zone struct {
	ID, Name string
	Proxied  bool // the address goes through Cloudflare, so there is a cache to clear
}

var (
	zoneID  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	records = regexp.MustCompile(`^(A|AAAA|CNAME)$`)
)

// Look finds the zone of an address with a key and tries out everything the key is for. wrong says in plain words what does not
// work; it never repeats what Cloudflare said.
func (s *Service) Look(ctx context.Context, token secrets.Secret, address string) (found Zone, wrong string) {
	host := hostname(address)
	silent := func(err error) string {
		s.log.Warn("cloudflare did not answer a connection test", "err", err)
		return "Cloudflare did not answer. Try again in a moment"
	}
	refused := func(status int) bool { return status == 400 || status == 401 || status == 403 }
	for name := host; strings.Contains(name, "."); _, name, _ = strings.Cut(name, ".") {
		status, answer, err := s.ask(ctx, token, http.MethodGet, "/zones?name="+url.QueryEscape(name), nil)
		switch {
		case refused(status):
			return found, "Cloudflare refused this key. Check that it is complete and has not expired"
		case err != nil:
			return found, silent(err)
		}
		for _, z := range list(answer) {
			id, _ := jsval.Text(jsval.Get(z, "id"))
			if called, _ := jsval.Text(jsval.Get(z, "name")); called != name || !zoneID.MatchString(id) {
				continue
			}
			if state, _ := jsval.Text(jsval.Get(z, "status")); state != "active" {
				return found, name + " is not active at Cloudflare yet. Finish the change of its name servers first"
			}
			found = Zone{ID: id, Name: name}
		}
		if found.ID != "" {
			break
		}
	}
	if found.ID == "" {
		return found, "This key does not see the domain of " + host + ". The domain must be in the Cloudflare account that made the key, and the key must be allowed to read the zone"
	}
	_, parent, _ := strings.Cut(host, ".")
	for _, name := range []string{host, "*." + parent} { // a record of its own wins over the wildcard
		status, answer, err := s.ask(ctx, token, http.MethodGet, "/zones/"+found.ID+"/dns_records?name="+url.QueryEscape(name), nil)
		switch {
		case refused(status):
			return found, "This key is not allowed to read the DNS records of " + found.Name
		case err != nil:
			return found, silent(err)
		}
		exists := false
		for _, r := range list(answer) {
			if kind, _ := jsval.Text(jsval.Get(r, "type")); records.MatchString(kind) {
				exists = true
				found.Proxied = found.Proxied || jsval.Get(r, "proxied") == true
			}
		}
		if exists {
			break
		}
	}
	status, _, err := s.ask(ctx, token, http.MethodPost, "/zones/"+found.ID+"/purge_cache", map[string][]string{"files": {address + "/sellright-connection-test"}})
	switch {
	case refused(status):
		return found, "This key is not allowed to clear the cache of " + found.Name
	case err != nil:
		return found, silent(err)
	}
	return found, ""
}

func list(answer any) []any {
	l, _ := jsval.Get(answer, "result").([]any)
	return l
}

// ask makes one call. An answer that is not a success is an error; status is 0 without an answer.
func (s *Service) ask(ctx context.Context, token secrets.Secret, method, path string, body any) (status int, answer any, err error) {
	var send io.Reader
	if body != nil {
		b, err := jsonx.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		send = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.endpoint+path, send)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, nil, err
	}
	answer = jsval.Parse(raw)
	if res.StatusCode < 200 || res.StatusCode > 299 || jsval.Get(answer, "success") == false {
		var why struct{ Errors []struct{ Code int } }
		_ = json.Unmarshal(raw, &why) // without a number it stays 0
		refused := &answered{status: res.StatusCode, text: res.Status}
		if len(why.Errors) > 0 {
			refused.code = why.Errors[0].Code
		}
		return res.StatusCode, nil, refused
	}
	return res.StatusCode, answer, nil
}
