package adminsettings

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	relayMode  = "default"
	relayField = "authCredential"
)

func presets() reqin.Type { return reqin.Enum("custom", "gmail", "ses", "postmark", "resend") }

// savedRelay is the store's relay, or nil: half a configuration is none.
func savedRelay(cfg obj) *reqin.Object {
	saved, ok := reqin.Parse(adminreq.At(cfg, "email", "smtp"), reqin.Shape(field("preset", presets()), field("host", reqin.String()), field("port", reqin.Int(reqin.Positive())),
		field("secure", reqin.Bool()), field("user", reqin.Optional(reqin.String())), field("from", reqin.Optional(reqin.String(reqin.Email())))))
	if !ok {
		return nil
	}
	return saved
}

// EmailSettings is GET /v1/admin/email/settings.
func (s *Service) EmailSettings() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		if s.SMTPHost != "" {
			return c.OK(obj{kv("envManaged", true), kv("config", nil), kv("credentialConfigured", true)})
		}
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		var configured bool
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			configured, err = adminreq.Exists(ctx, tx, "select 1 from store_secret where store_id = $1 and provider = 'smtp' and mode = $2 and field = $3 and last4 <> ''", tx.StoreID(), relayMode, relayField)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("envManaged", false), kv("config", savedRelay(cfg)), kv("credentialConfigured", configured)})
	})
}

type relay struct {
	host   string
	port   int64
	secure bool
}

func presetRelay(name string) relay {
	switch name {
	case "gmail":
		return relay{"smtp.gmail.com", 587, false}
	case "postmark":
		return relay{"smtp.postmarkapp.com", 587, false}
	case "resend":
		return relay{"smtp.resend.com", 465, true}
	}
	return relay{"", 587, false} // Amazon's host depends on the region
}

// relayAllowed refuses a relay that is not a public mail host: otherwise the settings page would scan this host's network. The
// mailer checks the address again for every mail, because a name can move.
func (s *Service) relayAllowed(ctx context.Context, r relay) error {
	bad := func(why string) error { return refuse(http.StatusBadRequest, why) }
	host := strings.TrimSuffix(jsnum.Lower(jsnum.Trim(r.host)), ".")
	if _, err := netip.ParseAddr(host); err == nil || len(host) > 253 || !walletHost.MatchString(host) || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") {
		return bad("SMTP host must be a public DNS name")
	}
	if !slices.Contains([]int64{25, 465, 587, 2465, 2525, 2587}, r.port) {
		return bad("SMTP port must be one of 25, 465, 587, 2465, 2525, 2587")
	}
	switch _, err := s.Outbound.AssertSafe(ctx, "https://"+host+"/"); {
	case errors.Is(err, outbound.ErrUnresolved):
		return bad("SMTP host could not be resolved")
	case err != nil:
		return bad("SMTP host must not point to a private, local or internal address")
	}
	return nil
}

// SetEmailSettings is PUT /v1/admin/email/settings. Only an owner may: the relay carries the links of staff invitations, and
// whoever runs it could read an owner's.
func (s *Service) SetEmailSettings() adminreq.Handler {
	opt := reqin.Optional
	body := reqin.Shape(field("preset", presets()), field("host", opt(reqin.String(reqin.Max(253)))), field("port", opt(reqin.Int(reqin.Positive(), reqin.AtMost(65535)))),
		field("secure", opt(reqin.Bool())), field("user", opt(reqin.String(reqin.Max(320)))), field("from", opt(reqin.String(reqin.Max(254), reqin.Email()))),
		field("credential", opt(reqin.String(reqin.Max(4096)))))
	in := editing("", nil, body)
	in.May = append(in.May, adminreq.Owner)
	return s.desk.Route(in, func(c *call) error {
		if s.SMTPHost != "" {
			return refuse(http.StatusConflict, "Email is managed by server configuration (SMTP_HOST is set)")
		}
		preset, credential := c.Body.Text("preset"), c.Body.Text("credential")
		r := presetRelay(preset)
		if c.Body.Has("host") {
			r.host = c.Body.Text("host")
		}
		if c.Body.Has("port") {
			r.port = c.Body.Int("port")
		}
		if c.Body.Has("secure") {
			r.secure = c.Body.Flag("secure")
		}
		if err := s.relayAllowed(c.Context(), r); err != nil {
			return err
		}
		saved := obj{kv("preset", preset), kv("host", r.host), kv("port", r.port), kv("secure", r.secure)}
		for _, name := range []string{"user", "from"} {
			if c.Body.Has(name) {
				saved.Add(name, c.Body.Text(name))
			}
		}
		var was *reqin.Object
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
			Before: func(ctx context.Context, tx *tenancy.Tx) error {
				now, err := asMember(ctx, tx, c)
				if err != nil {
					return err
				}
				return auth.RequireOwner(now)
			},
			Change: func(cfg obj) obj {
				was = savedRelay(cfg)
				return adminreq.Set(cfg, "email", adminreq.Set(adminreq.Object(adminreq.Value(cfg, "email")), "smtp", saved))
			},
			Record: func(ctx context.Context, tx *tenancy.Tx, _, _ obj) error { // the readiness check compares its time with that of the test email, so both are this program's
				return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: c.Admin.Email, Entity: "store", EntityID: tx.StoreID(), Action: "settings_update", At: s.now(),
					Data: obj{kv("section", "email_smtp"), kv("preset", preset), kv("host", r.host), kv("port", r.port)}})
			},
			After: func(ctx context.Context, tx *tenancy.Tx) error {
				if credential == "" {
					return s.keepLogin(ctx, tx, c, was, r)
				}
				if err := s.seal(ctx, tx, c, secrets.SMTP, relayMode, relayField, credential, nil); err != nil {
					return err
				}
				return s.auditSecret(ctx, tx, c, secrets.SMTP, relayMode, relayField, credential)
			},
		}); err != nil {
			return err
		}
		s.Mail.Forget(c.Store.StoreID)
		return c.OK(done())
	})
}

// keepLogin lets the saved password stay only with the server and the user name it was typed for. Nobody can read it, so nobody may
// have it sent somewhere else either: another login needs it again, and a relay without a login has no use for it.
func (s *Service) keepLogin(ctx context.Context, tx *tenancy.Tx, c *call, was *reqin.Object, r relay) error {
	host := func(v string) string { return strings.TrimSuffix(jsnum.Lower(jsnum.Trim(v)), ".") }
	user := c.Body.Text("user")
	if was != nil && host(was.Text("host")) == host(r.host) && was.Int("port") == r.port && was.Flag("secure") == r.secure && was.Text("user") == user {
		return nil
	}
	saved, err := adminreq.Exists(ctx, tx, "select 1 from store_secret where store_id = $1 and provider = $2 and mode = $3 and field = $4", tx.StoreID(), string(secrets.SMTP), relayMode, relayField)
	if err != nil || !saved {
		return err
	}
	if user != "" {
		return coded(http.StatusBadRequest, "VALIDATION_ERROR", "credential", "Enter the password again: the saved one belongs to the previous mail server or username")
	}
	if _, err := tx.Exec(ctx, "delete from store_secret where store_id = $1 and provider = $2 and mode = $3 and field = $4", tx.StoreID(), string(secrets.SMTP), relayMode, relayField); err != nil {
		return err
	}
	return c.Audit(ctx, tx, "store_secret", string(secrets.SMTP)+":"+relayMode+":"+relayField, "secret_delete", obj{kv("provider", string(secrets.SMTP)), kv("mode", relayMode), kv("field", relayField)})
}

// TestEmail is POST /v1/admin/email/settings/test-send. The answer names a kind of failure, never what the other side said.
func (s *Service) TestEmail() adminreq.Handler {
	in := adminreq.Input{Body: reqin.Shape(field("to", reqin.String(reqin.Max(254), reqin.Email()))), May: []adminreq.May{adminreq.Write}}
	return s.desk.Route(in, func(c *call) error {
		started := s.now() // settings saved while the message is under way were not tested by it
		wrong, err := s.testRelay(c, c.Body.Text("to"))
		if err != nil {
			return err
		}
		if wrong != "" {
			return c.OK(obj{kv("delivered", false), kv("error", wrong)})
		}
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{Change: func(cfg obj) obj { // a store goes live only with mail that was tested
			return adminreq.Set(cfg, "email", adminreq.Set(adminreq.Object(adminreq.Value(cfg, "email")), "verifiedAt", jsval.ISO(started)))
		}}); err != nil {
			return err
		}
		return c.OK(obj{kv("delivered", true)})
	})
}

func (s *Service) testRelay(c *call, to string) (wrong string, err error) {
	if s.SMTPHost != "" {
		err := s.Mail.Send(c.Context(), "", delivery.Mail{To: to, Subject: "SellRight test email", Text: "Test email from SellRight.", HTML: "<p>Test email from SellRight.</p>"})
		switch {
		case err == nil:
			return "", nil
		case errors.Is(err, delivery.ErrNotConfigured), errors.Is(err, delivery.ErrForbiddenSender):
			return err.Error(), nil
		}
		return "Could not deliver through the server-configured SMTP account", nil
	}
	_, cfg, err := s.configOf(c)
	if err != nil {
		return "", err
	}
	saved := savedRelay(cfg)
	if saved == nil {
		return "No SMTP settings saved yet", nil
	}
	var credential secrets.Secret
	if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
		r, err := secrets.Resolve(ctx, tx, s.Key, secrets.Scope{Provider: secrets.SMTP, Mode: relayMode, Field: relayField}, "")
		credential = r.Value
		return err
	}); err != nil {
		return "", err
	}
	if err := s.Mail.Test(c.Context(), saved.Text("host"), int(saved.Int("port")), saved.Flag("secure"), saved.Text("user"), credential, to); err != nil {
		return err.Error(), nil
	}
	return "", nil
}
