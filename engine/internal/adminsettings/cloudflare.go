package adminsettings

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var cloudflareKey = regexp.MustCompile(`^[A-Za-z0-9_-]{20,256}$`)

// connectionOf is what an answer says about a saved connection, or nil.
func connectionOf(cfg obj) any {
	saved, ok := reqin.Parse(adminreq.Value(cfg, cache.ConfigKey), reqin.Shape(field("zoneId", reqin.String()), field("zone", reqin.String()), field("address", reqin.String()),
		field("proxied", reqin.Bool()), field("checkedAt", reqin.String())))
	if !ok {
		return nil
	}
	return connection(saved.Text("zone"), saved.Text("address"), saved.Flag("proxied"), saved.Text("checkedAt"))
}

func connection(zone, address string, proxied bool, checkedAt string) obj {
	return obj{kv("zone", zone), kv("address", address), kv("proxied", proxied), kv("checkedAt", checkedAt)}
}

// CloudflareSettings is GET /v1/admin/cloudflare/settings.
func (s *Service) CloudflareSettings() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		shop, err := s.storefrontOf(c, cfg)
		if err != nil {
			return err
		}
		return c.OK(obj{kv("address", orNil(shop.URL)), kv("reason", orNil(shop.Reason)), kv("managedByServer", s.Cache.Managed(c.Store.Slug)), kv("connection", connectionOf(cfg))})
	})
}

func orNil(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// ownersOnly refuses everyone but an owner, also one who lost the role while the request ran.
func ownersOnly(c *call) adminreq.Step {
	return func(ctx context.Context, tx *tenancy.Tx) error {
		now, err := asMember(ctx, tx, c)
		if err != nil {
			return err
		}
		return auth.RequireOwner(now)
	}
}

// ConnectCloudflare is PUT /v1/admin/cloudflare/settings. It tries the key first and saves it only if it can do all that it is for.
// Without a key it tries the saved one again.
func (s *Service) ConnectCloudflare() adminreq.Handler {
	in := editing("", nil, reqin.Shape(field("token", reqin.Optional(reqin.String(reqin.Max(512))))))
	in.May = append(in.May, adminreq.Owner)
	return s.desk.Route(in, func(c *call) error {
		if s.Cache.Managed(c.Store.Slug) {
			return refuse(http.StatusConflict, "Cloudflare is set up in the server's configuration, which wins over a connection made here")
		}
		bad := func(why string) error { return coded(http.StatusBadRequest, "VALIDATION_ERROR", "token", why) }
		sent := secrets.Secret(strings.TrimSpace(c.Body.Text("token")))
		if sent != "" && !cloudflareKey.MatchString(sent.Reveal()) {
			return bad("This is not a Cloudflare API token")
		}
		_, cfg, err := s.configOf(c)
		if err != nil {
			return err
		}
		shop, err := s.storefrontOf(c, cfg)
		if err != nil {
			return err
		}
		if shop.URL == "" {
			return bad(shop.Reason)
		}
		token := sent
		if token == "" {
			if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
				token, err = s.Cache.SavedKey(ctx, tx)
				return err
			}); err != nil {
				return err
			}
			if token == "" {
				return bad("Paste the key first")
			}
		}
		zone, wrong := s.Cache.Look(c.Context(), token, shop.URL)
		if wrong != "" {
			return bad(wrong)
		}
		made := connection(zone.Name, shop.URL, zone.Proxied, jsval.ISO(s.now()))
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{ // the new entry in the config also clears the shop's cache
			Before: func(ctx context.Context, tx *tenancy.Tx) error {
				if err := ownersOnly(c)(ctx, tx); err != nil || sent != "" {
					return err
				}
				if now, err := s.Cache.SavedKey(ctx, tx); err != nil || now != token {
					if err == nil {
						err = refuse(http.StatusConflict, "The connection changed meanwhile. Load the page again")
					}
					return err
				}
				return nil
			},
			Change: func(cfg obj) obj {
				return adminreq.Set(cfg, cache.ConfigKey, append(obj{kv("zoneId", zone.ID)}, made...))
			},
			Record: record(c, "settings_update", func(_, _ obj) obj {
				return obj{kv("section", "cloudflare"), kv("zone", zone.Name), kv("address", shop.URL)}
			}),
			After: func(ctx context.Context, tx *tenancy.Tx) error {
				if sent == "" {
					return nil
				}
				if err := s.seal(ctx, tx, c, cache.KeyProvider, cache.KeyMode, cache.KeyField, sent.Reveal(), nil); err != nil {
					return err
				}
				return s.auditSecret(ctx, tx, c, cache.KeyProvider, cache.KeyMode, cache.KeyField, sent.Reveal())
			},
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("connection", made)})
	})
}

// DisconnectCloudflare is DELETE /v1/admin/cloudflare/settings. The key goes with the connection.
func (s *Service) DisconnectCloudflare() adminreq.Handler {
	in := editing("", nil, nil)
	in.May = append(in.May, adminreq.Owner)
	return s.desk.Route(in, func(c *call) error {
		if _, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
			Before: ownersOnly(c),
			Change: func(cfg obj) obj { return adminreq.Drop(cfg, cache.ConfigKey) },
			Record: record(c, "settings_update", func(_, _ obj) obj { return obj{kv("section", "cloudflare"), kv("zone", nil)} }),
			After: func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := tx.Exec(ctx, "delete from store_secret where store_id = $1 and provider = $2", tx.StoreID(), string(cache.KeyProvider))
				return err
			},
		}); err != nil {
			return err
		}
		return c.OK(done())
	})
}
