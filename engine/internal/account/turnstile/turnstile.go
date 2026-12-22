// Package turnstile is the bot check of the public forms. Every failure to verify refuses the request.
package turnstile

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Config is the deployment's setting.
type Config struct {
	Production bool   // NODE_ENV=production
	Disabled   bool   // TURNSTILE_DISABLED=true: stores without a secret are not checked, even in production
	Secret     string // TURNSTILE_SECRET_KEY, used by stores without their own
}

func ConfigFromLookup(get func(string) (string, bool)) Config {
	env, _ := get("NODE_ENV")
	off, _ := get("TURNSTILE_DISABLED")
	secret, _ := get("TURNSTILE_SECRET_KEY")
	return Config{Production: env == "production", Disabled: off == "true", Secret: secret}
}

// AccountSecret is the secret of a store's sign-in routes. A store setting that is present but not usable text means no
// secret: it does not fall back to the deployment's.
func (c Config) AccountSecret(config json.RawMessage) string {
	root := jsval.Parse(config)
	if s, ok := jsval.Trimmed(jsval.Get(root, "turnstile", "secretKey")); ok {
		return s
	}
	for _, key := range []string{"turnstileSecretKey", "turnstile_secret_key", "turnstileSecret"} {
		if v := jsval.Get(root, key); v != nil {
			s, _ := jsval.Trimmed(v)
			return s
		}
	}
	return jsnum.Trim(c.Secret)
}

// FormSecret is the secret of the contact, waiting-list, newsletter and tracking forms. The source looks the same settings
// up in another order.
func (c Config) FormSecret(config json.RawMessage) string {
	root := jsval.Parse(config)
	for _, path := range [][]string{{"turnstileSecret"}, {"turnstileSecretKey"}, {"turnstile_secret_key"}, {"turnstile", "secretKey"}} {
		if s, _ := jsval.Text(jsval.Get(root, path...)); s != "" {
			return jsnum.Trim(s)
		}
	}
	return jsnum.Trim(c.Secret)
}

const verifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

// Verify asks Cloudflare whether token is a passed challenge. Without a secret there is nothing to ask: production refuses
// unless the operator opted out, development passes.
func (c Config) Verify(ctx context.Context, client *http.Client, secret, token, remoteIP string) bool {
	if secret == "" {
		return c.Disabled || !c.Production
	}
	if token = jsnum.Trim(token); token == "" {
		return false
	}
	form := url.Values{"secret": {secret}, "response": {token}}
	if remoteIP != "" && remoteIP != "unknown" {
		form.Set("remoteip", remoteIP)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, verifyURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var answer struct {
		Success any `json:"success"`
	}
	return res.StatusCode/100 == 2 && json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&answer) == nil && answer.Success == true
}
