package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// Shelf is a private R2 bucket with the S3 key to it. The key is the Cloudflare key in another form: its id, and the SHA-256 of its
// value. It reaches what that key may do in R2, and nothing else in the account.
type Shelf struct {
	Endpoint, Bucket, AccessKey string
	Secret                      secrets.Secret
	Made                        bool // the bucket was not there before
}

// Account is a Cloudflare account that a key reaches.
type Account struct{ ID, Name string }

const (
	notEntitled   = 10042 // R2 was never switched on in the account
	bucketExists  = 10073
	bucketMissing = 10006
)

var (
	accountID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	tokenID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	shelfName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

// ShelfName reports whether R2 takes a name for a bucket.
func ShelfName(name string) bool { return shelfName.MatchString(name) }

// Shelve finds or makes a private bucket and lets browsers on origin send files to it. With a key that reaches several accounts and
// none named, it returns them and does nothing. wrong says in plain words what does not work; it never repeats what Cloudflare said.
func (s *Service) Shelve(ctx context.Context, token secrets.Secret, account, name, origin string) (made Shelf, among []Account, wrong string) {
	const denied = "This key may not manage R2. Make it with the link above, so that it has the permissions it needs"
	say := func(doing string, err error) string {
		var a *answered
		switch {
		case errors.As(err, &a) && a.code == notEntitled:
			return "R2 is not switched on in this Cloudflare account yet. Open R2 at Cloudflare once, choose a plan (there is a free amount), and try again"
		case errors.As(err, &a) && (a.status == http.StatusUnauthorized || a.status == http.StatusForbidden):
			return denied
		}
		s.log.Warn("cloudflare did not do what connecting a bucket needs", "doing", doing, "err", err)
		return "Cloudflare did not answer as expected while " + doing + ". Try again in a moment"
	}

	status, answer, err := s.ask(ctx, token, http.MethodGet, "/accounts?per_page=50", nil)
	switch {
	case status == 400 || status == 401 || status == 403:
		return made, nil, "Cloudflare refused this key. Check that it is complete and has not expired"
	case err != nil:
		return made, nil, say("finding the account", err)
	}
	for _, a := range list(answer) {
		id, _ := jsval.Text(jsval.Get(a, "id"))
		called, _ := jsval.Text(jsval.Get(a, "name"))
		if accountID.MatchString(id) {
			among = append(among, Account{ID: id, Name: called})
		}
	}
	if account != "" {
		among = slices.DeleteFunc(among, func(a Account) bool { return a.ID != account })
	}
	switch len(among) {
	case 0:
		return made, nil, "This key does not see your Cloudflare account. Make it with the link above, so that it has the permissions it needs"
	case 1:
		account = among[0].ID
	default:
		return made, among, ""
	}

	id := ""
	for _, at := range []string{"/user/tokens/verify", "/accounts/" + account + "/tokens/verify"} { // a key belongs to a person or to the account
		if _, answer, err = s.ask(ctx, token, http.MethodGet, at, nil); err == nil {
			if state, _ := jsval.Text(jsval.Get(answer, "result", "status")); state == "active" {
				id, _ = jsval.Text(jsval.Get(answer, "result", "id"))
			}
			break
		}
	}
	if err != nil {
		return made, nil, say("checking the key", err)
	}
	if !tokenID.MatchString(id) {
		return made, nil, "This key is not active at Cloudflare"
	}

	buckets := "/accounts/" + account + "/r2/buckets"
	at := buckets + "/" + name
	_, _, err = s.ask(ctx, token, http.MethodGet, at, nil)
	if code(err) == bucketMissing || is(err, http.StatusNotFound) {
		if _, _, err = s.ask(ctx, token, http.MethodPost, buckets, map[string]string{"name": name}); err == nil {
			made.Made = true
		} else if code(err) == bucketExists { // made meanwhile, or in a jurisdiction that this address does not reach
			return made, nil, "A bucket with this name exists and could not be opened. Choose another name"
		}
	}
	if err != nil {
		return made, nil, say("making the bucket", err)
	}
	if !made.Made { // a new bucket is private; one that was there can have an address that the public reads
		_, answer, err = s.ask(ctx, token, http.MethodGet, at+"/domains/managed", nil)
		if err != nil {
			return made, nil, say("checking that the bucket is private", err)
		}
		if jsval.Get(answer, "result", "enabled") == true {
			return made, nil, "Anyone can read this bucket at its r2.dev address. Switch that address off at Cloudflare, or choose another name to get a new bucket"
		}
		_, answer, err = s.ask(ctx, token, http.MethodGet, at+"/domains/custom", nil)
		if err != nil {
			return made, nil, say("checking that the bucket is private", err)
		}
		domains, _ := jsval.Get(answer, "result", "domains").([]any)
		for _, d := range domains {
			if jsval.Get(d, "enabled") == true {
				where, _ := jsval.Text(jsval.Get(d, "domain"))
				return made, nil, "Anyone can read this bucket at " + where + ". Remove that domain from the bucket at Cloudflare, or choose another name to get a new bucket"
			}
		}
	}

	var rules []any
	if !made.Made {
		status, answer, err = s.ask(ctx, token, http.MethodGet, at+"/cors", nil)
		if err != nil && status != http.StatusNotFound {
			return made, nil, say("reading the bucket's rule for uploads", err)
		}
		rules, _ = jsval.Get(answer, "result", "rules").([]any)
	}
	if !slices.ContainsFunc(rules, func(r any) bool {
		return has(r, "origins", origin) && has(r, "methods", http.MethodPut) && has(r, "headers", "content-type")
	}) {
		rules = append(rules, map[string]any{ // what is there stays
			"allowed": map[string]any{"origins": []string{origin}, "methods": []string{http.MethodPut}, "headers": []string{"content-type"}}, "maxAgeSeconds": 3600})
		if _, _, err = s.ask(ctx, token, http.MethodPut, at+"/cors", map[string]any{"rules": rules}); err != nil {
			return made, nil, say("letting this admin send files to the bucket", err)
		}
	}

	sum := sha256.Sum256([]byte(token.Reveal()))
	made.Endpoint, made.Bucket, made.AccessKey, made.Secret = "https://"+account+".r2.cloudflarestorage.com", name, id, secrets.Secret(hex.EncodeToString(sum[:]))
	return made, nil, ""
}

func has(rule any, name, want string) bool {
	all, _ := jsval.Get(rule, "allowed", name).([]any)
	return slices.Contains(all, any(want))
}

// answered is an answer that is not a success. It keeps Cloudflare's number for the reason, not its words, which may repeat request data.
type answered struct {
	status, code int
	text         string
}

func (a *answered) Error() string { return "cloudflare answered " + a.text }

func is(err error, status int) bool {
	a := (*answered)(nil)
	return errors.As(err, &a) && a.status == status
}

func code(err error) int {
	if a := (*answered)(nil); errors.As(err, &a) {
		return a.code
	}
	return 0
}
