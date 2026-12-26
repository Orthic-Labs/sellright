package licensing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
)

// Turnstile asks Cloudflare whether a person sent a request. It fails closed: with a secret, only an explicit yes
// passes. Without one, production refuses unless the operator turned the check off.
type Turnstile struct {
	Secret     string // TURNSTILE_SECRET_KEY; a store's own secret comes first
	Disabled   bool   // TURNSTILE_DISABLED=true
	Production bool
	Client     *http.Client // nil: http.DefaultClient
	Keys       storekeys.Reader
}

const siteVerify = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

func (t Turnstile) secretFor(config json.RawMessage) string {
	c := fields(config)
	for _, raw := range []json.RawMessage{c["turnstileSecret"], c["turnstileSecretKey"], c["turnstile_secret_key"], fields(c["turnstile"])["secretKey"]} {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
	}
	return t.Secret
}

// Verify checks a token against the store's secret.
func (t Turnstile) Verify(ctx context.Context, storeID string, storeConfig json.RawMessage, token, ip string) bool {
	secret, err := t.Keys.Open(ctx, storeID, storekeys.TurnstileForms, jsnum.Trim(t.secretFor(storeConfig)))
	if err != nil {
		return false
	}
	if secret == "" {
		return t.Disabled || !t.Production
	}
	if token = jsnum.Trim(token); token == "" {
		return false
	}
	form := url.Values{"secret": {secret}, "response": {token}}
	if ip != "" && ip != "unknown" {
		form.Set("remoteip", ip)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, siteVerify, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := t.Client
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(q)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct{ Success any }
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return err == nil && res.StatusCode/100 == 2 && json.Unmarshal(body, &answer) == nil && answer.Success == true
}
