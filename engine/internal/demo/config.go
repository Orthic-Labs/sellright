package demo

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
)

// forbidden are settings that would give the demo a way out: keys, mail, a second database, gateway accounts. The
// original's pattern lets STRIPE_SECRET_KEY_TEST, STRIPE_SECRET_KEY_LIVE and every NAME_FILE form through, which this
// engine reads; they are refused here too.
var forbidden = regexp.MustCompile(`^(STRIPE_.*(KEY|SECRET)(_TEST|_LIVE)?|SMTP_HOST|SMTP_PASS|GMAIL_USER|EMAIL_PASS|APNS_KEY_P8|SOURCE_DATABASE_URL)(_FILE)?$|^GATEWAY_ACCOUNTS_JSON_FILE$`)

// stripped is what run.mjs removes from the inherited environment before it applies its own file.
var stripped = regexp.MustCompile(`^(DATABASE_URL|STRIPE_|SMTP_|GMAIL_|EMAIL_PASS|APNS_|GATEWAY_ACCOUNTS|SOURCE_DATABASE_URL)`)

type environment map[string]string

func (e environment) lookup(name string) (string, bool) { v, ok := e[name]; return v, ok }

// loadEnvironment is run.mjs: with DEMO_RUNTIME_CONFIG (its runtime.json) the inherited credentials are dropped and the
// file's settings laid over the rest, without the owner connection. Without it the environment is used as it is.
func loadEnvironment(environ []string, readFile func(string) ([]byte, error)) (environment, error) {
	e := environment{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		e[k] = v
	}
	path := e["DEMO_RUNTIME_CONFIG"]
	if path == "" {
		return e, nil
	}
	raw, err := readFile(path)
	if err != nil {
		return nil, errors.New("DEMO_RUNTIME_CONFIG: the file cannot be read")
	}
	v, err := parseJSON(raw)
	o, ok := v.(*object)
	if err != nil || !ok {
		return nil, errors.New("DEMO_RUNTIME_CONFIG: not a JSON object")
	}
	for k := range e {
		if stripped.MatchString(k) {
			delete(e, k)
		}
	}
	for _, k := range o.keys {
		if k != "DATABASE_URL_OWNER" {
			e[k] = jsString(o.m[k])
		}
	}
	return e, nil
}

// demoDatabase is the only database the demo will serve.
const demoDatabase = "sellright_demo"

// refuse stops a start that is not the isolated demo. No message carries a value.
func refuse(e environment) error {
	u, err := url.Parse(e["DATABASE_URL"])
	// A dbname or database parameter would win over the path, so it is refused with a wrong path.
	if err != nil || u.EscapedPath() != "/"+demoDatabase || u.Query().Has("dbname") || u.Query().Has("database") ||
		e["SELLRIGHT_DEMO"] != "1" || e["SMTP_ENABLED"] != "false" || e["JOBS_ENABLED"] != "0" {
		return errors.New("Isolated demo configuration required")
	}
	var keys []string
	for k, v := range e {
		if v != "" && forbidden.MatchString(k) {
			keys = append(keys, k)
		}
	}
	if slices.Sort(keys); len(keys) > 0 {
		return fmt.Errorf("External service configuration forbidden: %s", keys[0])
	}
	if a := e["GATEWAY_ACCOUNTS_JSON"]; a != "" && a != "[]" {
		return errors.New("Gateway accounts forbidden")
	}
	return nil
}

var osReadFile = os.ReadFile
