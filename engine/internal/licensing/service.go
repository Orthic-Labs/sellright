// Package licensing issues licences, activates devices on them, and answers the apps that ask whether they may run.
//
// The server decides and signs; the app checks the signature offline. So two things must never drift from what shipped
// apps expect: the bytes that are signed (sign.go) and the status an app reads as "drop your rights" (routes.go).
package licensing

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Store is the store a request is about.
type Store = stores.Store

// Config holds the settings of the app routes, with their environment names.
type Config struct {
	AppKeyHeaders  []string // APPS_APP_KEY_HEADERS
	DeviceHeader   string   // APPS_DEVICE_HEADER
	LicenseHeader  string   // APPS_LICENSE_HEADER
	FallbackStore  string   // APPS_FALLBACK_STORE_SLUG: the store of app keys that name none; "" refuses them
	DownloadSecret string   // DOWNLOAD_URL_SECRET; "" turns downloads off
	DownloadDir    string   // DOWNLOAD_DIR
	RedirectHosts  string   // ARTIFACT_EXTERNAL_HOST_ALLOWLIST
}

// ConfigFromLookup reads the settings with env.ts's names and defaults.
func ConfigFromLookup(get func(string) (string, bool)) (Config, error) {
	or := func(name, def string) string {
		if v, ok := get(name); ok {
			return v
		}
		return def
	}
	c := Config{DeviceHeader: jsnum.Trim(or("APPS_DEVICE_HEADER", "x-viewright-device")), LicenseHeader: jsnum.Trim(or("APPS_LICENSE_HEADER", "x-viewright-license")),
		FallbackStore: jsnum.Trim(or("APPS_FALLBACK_STORE_SLUG", "")), DownloadSecret: or("DOWNLOAD_URL_SECRET", ""), DownloadDir: or("DOWNLOAD_DIR", "var/downloads"),
		RedirectHosts: or("ARTIFACT_EXTERNAL_HOST_ALLOWLIST", "")}
	for _, h := range strings.Split(or("APPS_APP_KEY_HEADERS", "x-viewright-app,x-app-key"), ",") {
		if h = jsnum.Trim(h); h != "" {
			c.AppKeyHeaders = append(c.AppKeyHeaders, h)
		}
	}
	if c.DeviceHeader == "" || c.LicenseHeader == "" {
		return c, errors.New("APPS_DEVICE_HEADER and APPS_LICENSE_HEADER must name a header")
	}
	return c, nil
}

// TrialMailer sends a rendered trial key. The key is in no answer: only somebody who reads that mailbox gets it.
type TrialMailer func(ctx context.Context, storeID string, m effects.Email) error

// Deps are the collaborators. All are required except the zero values of Rules and Turnstile.
type Deps struct {
	DB        *tenancy.DB
	Stores    *stores.Resolver
	StoreFor  func(*http.Request) (*Store, error)
	Auth      *auth.Service
	Limiter   *ratelimit.Limiter
	ClientIP  func(*http.Request) string
	Signer    *Signer
	Rules     Rules
	Turnstile Turnstile
	Mail      effects.Config // the deployment's mail identity; a store's own settings come first
	SendTrial TrialMailer
	Log       *slog.Logger
	Now       func() time.Time // nil: the clock
}

type Service struct {
	Deps
	cfg   Config
	mails *effects.Service
}

func New(cfg Config, d Deps) (*Service, error) {
	if d.DB == nil || d.Stores == nil || d.StoreFor == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.Signer == nil || d.SendTrial == nil || d.Log == nil {
		return nil, errors.New("licensing: a dependency is missing")
	}
	for app, p := range d.Rules.Devices {
		if p.Marker == "" {
			return nil, errors.New("licensing: the device policy of " + app + " has no marker")
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	mails, err := effects.New(d.Mail)
	if err != nil {
		return nil, err
	}
	return &Service{d, cfg, mails}, nil
}

// now is new Date(): stored and compared at millisecond precision, as the other engine does.
func (s *Service) now() time.Time { return s.Now().UTC().Truncate(time.Millisecond) }

// Budgets. The rows are shared with the other engine: changing a name or a number here alone splits the budget.
const (
	trialBucket, trialWindow, trialLimit    = "apps-trial", time.Hour, 5
	actionBucket, actionWindow, actionLimit = "apps-license-action", 15 * time.Minute, 20
	appIPBucket, appIPWindow, appIPLimit    = "apps-ip", time.Minute, 60
)

// take counts one attempt of a caller on an identifier, and returns the seconds to wait when there were too many. It
// limits guessing keys without locking out other people behind the same address. Checking and counting are one step, so
// that requests sent at once cannot all pass the check.
func (s *Service) take(ctx context.Context, bucket string, window time.Duration, limit int, ip, identifier string) (int, error) {
	return s.Limiter.Backend().Consume(ctx, bucket, ratelimit.IPKey(ip)+"|"+jsnum.Lower(identifier), window, limit)
}

// takeIP counts against the caller's address alone: the limit above does not stop one that varies the key.
func (s *Service) takeIP(ctx context.Context, route, ip string) (int, error) {
	key, err := jsonx.Marshal([]string{route, ratelimit.IPKey(ip)})
	if err != nil {
		return 0, err
	}
	return s.Limiter.Backend().Consume(ctx, appIPBucket, string(key), appIPWindow, appIPLimit)
}

func (s *Service) extensions(path ExtensionPath, body json.RawMessage) (map[string]json.RawMessage, error) {
	if s.Rules.Policy.Extensions == nil {
		return map[string]json.RawMessage{}, nil
	}
	return s.Rules.Policy.Extensions(path, body)
}

func (s *Service) preRoute(r *http.Request, body json.RawMessage, ext map[string]json.RawMessage) error {
	if s.Rules.Policy.PreRoute == nil {
		return nil
	}
	if e := s.Rules.Policy.PreRoute(body, ext, func(name string) string { v, _ := auth.Header(r, name); return v }); e != nil {
		return e
	}
	return nil
}

// plain is the answer format of the unversioned licence routes, which shipped apps read.
type plain struct {
	OK      bool   `json:"ok"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message"`
}

func refuse(w http.ResponseWriter, status int, code, message string) error {
	return httpx.WriteJSON(w, status, plain{false, code, message})
}
