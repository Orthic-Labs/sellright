package adminsettings

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type endpoint struct {
	ID      string   `json:"id"`
	URL     string   `json:"url"`
	Topics  []string `json:"topics"`
	Enabled bool     `json:"enabled"`
}

func (e *endpoint) fields() []any { return []any{&e.ID, &e.URL, &e.Topics, &e.Enabled} }

const readEndpoints = "select id::text, url, topics, enabled from webhook_endpoint"

// Webhooks is GET /v1/admin/webhooks. The signing secret was shown once, when the endpoint was made.
func (s *Service) Webhooks() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var items []endpoint
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = adminreq.Scan(ctx, tx, (*endpoint).fields, readEndpoints+" order by created_at desc, id desc")
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("items", items)})
	})
}

func merchantTopics(topics []string) error {
	if slices.Contains(topics, "health.canary") {
		return coded(http.StatusBadRequest, "reserved_topic", "topics", "health.canary is a reserved topic")
	}
	return nil
}

// safeURL returns the address in normal form. One that leads into this host's network is the caller's error, with its reason.
func (s *Service) safeURL(ctx context.Context, raw string) (string, error) {
	u, err := s.Outbound.AssertSafe(ctx, raw)
	if err != nil && strings.HasPrefix(err.Error(), "Outbound URL") {
		return "", refuse(http.StatusBadRequest, err.Error())
	}
	return u, err
}

// CreateWebhook is POST /v1/admin/webhooks.
func (s *Service) CreateWebhook() adminreq.Handler {
	body := reqin.Shape(field("url", reqin.String(reqin.URL())), field("topics", reqin.Array(reqin.String(), reqin.Min(1))))
	return s.desk.Route(adminreq.Input{Body: body, May: []adminreq.May{adminreq.Permitted("webhooks")}}, func(c *call) error {
		topics := adminreq.Texts(c.Body.List("topics"))
		if err := merchantTopics(topics); err != nil {
			return err
		}
		address, err := s.safeURL(c.Context(), c.Body.Text("url"))
		if err != nil {
			return err
		}
		id, secret := "", adminreq.RandomHex(24)
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if err := tx.QueryRow(ctx, "insert into webhook_endpoint (store_id, url, topics, secret) values ($1, $2, $3, $4) returning id::text", tx.StoreID(), address, topics, secret).Scan(&id); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "webhook_endpoint", id, "create", obj{kv("url", address), kv("topics", topics)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", id), kv("secret", secret)})
	})
}

// EditWebhook is PATCH /v1/admin/webhooks/{id}.
func (s *Service) EditWebhook() adminreq.Handler {
	body := reqin.Shape(field("url", reqin.String(reqin.URL())), field("topics", reqin.Array(reqin.String())), field("enabled", reqin.Bool())).Partial()
	columns := []adminreq.Column{{Field: "topics", Name: "topics"}, {Field: "enabled", Name: "enabled"}}
	return s.desk.Route(managing("id", body), func(c *call) error {
		if err := merchantTopics(adminreq.Texts(c.Body.List("topics"))); err != nil {
			return err
		}
		after := adminreq.Fields(c.Body)
		if c.Body.Has("url") {
			address, err := s.safeURL(c.Context(), c.Body.Text("url"))
			if err != nil {
				return err
			}
			after = adminreq.Set(after, "url", address)
		}
		return changed(c, "webhook not found", func(ctx context.Context, tx *tenancy.Tx) error {
			var e endpoint
			if err := one(tx.QueryRow(ctx, readEndpoints+" where id = $1 for update", c.ID).Scan(e.fields()...)); err != nil {
				return err
			}
			sets, args, err := adminreq.Changes(c.Body, columns, []any{c.ID, adminreq.Value(after, "url")})
			if err != nil || len(after) == 0 {
				return err
			}
			if _, err := tx.Exec(ctx, "update webhook_endpoint set "+strings.Join(append(sets, "url = coalesce($2, url)"), ", ")+" where id = $1", args...); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "webhook_endpoint", c.ID, "update", obj{kv("before", obj{kv("url", e.URL), kv("topics", e.Topics), kv("enabled", e.Enabled)}), kv("after", after)})
		})
	})
}

// DeleteWebhook is DELETE /v1/admin/webhooks/{id}. What was waiting for the endpoint goes with it.
func (s *Service) DeleteWebhook() adminreq.Handler {
	return s.desk.Route(managing("id", nil), func(c *call) error {
		return changed(c, "", func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := tx.Exec(ctx, "delete from webhook_delivery where endpoint_id = $1", c.ID); err != nil {
				return err
			}
			var address string
			if err := one(tx.QueryRow(ctx, "delete from webhook_endpoint where id = $1 returning url", c.ID).Scan(&address)); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "webhook_endpoint", c.ID, "delete", obj{kv("url", address)})
		})
	})
}

type currencyRate struct {
	StoreID  string `json:"storeId"`
	Currency string `json:"currency"`
	Rate     int64  `json:"rate"`
	Enabled  bool   `json:"enabled"`
}

// CurrencyRates is GET /v1/admin/currency-rates. The rates only show prices in another currency; nothing is charged in them.
func (s *Service) CurrencyRates() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var items []currencyRate
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = adminreq.Scan(ctx, tx, func(r *currencyRate) []any { return []any{&r.StoreID, &r.Currency, &r.Rate, &r.Enabled} },
				"select store_id::text, currency, rate, enabled from currency_rate order by currency")
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("items", items)})
	})
}

// maxInt4 is what the integer columns hold. A larger number is the client's error, not a failure of the database.
const maxInt4 = 1<<31 - 1

// SetCurrencyRate is PUT /v1/admin/currency-rates/{currency}.
func (s *Service) SetCurrencyRate() adminreq.Handler {
	in := managing("currency", reqin.Shape(field("rate", reqin.Int(reqin.AtLeast(1), reqin.AtMost(maxInt4))), field("enabled", reqin.Default(reqin.Bool(), true))))
	in.ID = reqin.String(reqin.Exactly(3))
	return s.desk.Route(in, func(c *call) error {
		code, rate, on := jsval.Upper(c.ID), c.Body.Int("rate"), c.Body.Flag("enabled")
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := tx.Exec(ctx, `insert into currency_rate (store_id, currency, rate, enabled) values ($1, $2, $3, $4)
				on conflict (store_id, currency) do update set rate = excluded.rate, enabled = excluded.enabled`, tx.StoreID(), code, rate, on); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "currency_rate", code, "upsert", obj{kv("rate", rate), kv("enabled", on)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("currency", code), kv("rate", rate)})
	})
}
