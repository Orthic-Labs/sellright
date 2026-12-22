package adminsettings

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const maxPreference = 64 * 1024

func preferenceKey() reqin.Type {
	return reqin.String(reqin.Pattern(`^[a-z0-9][a-z0-9._-]{0,63}$`))
}

// Preference is GET /v1/admin/preferences/{key}. An admin reaches only their own.
func (s *Service) Preference() adminreq.Handler {
	return s.desk.Route(adminreq.Input{Param: "key", ID: preferenceKey()}, func(c *call) error {
		var raw *string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "select value::text from admin_preference where store_id = $1 and admin_user_id = $2 and key = $3", tx.StoreID(), c.Admin.ID, c.ID).Scan(&raw)
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}); err != nil {
			return err
		}
		value, err := jsval.Canonical(raw)
		if err != nil {
			return err
		}
		return c.OK(obj{kv("key", c.ID), kv("value", value)})
	})
}

// SetPreference is PUT /v1/admin/preferences/{key}.
func (s *Service) SetPreference() adminreq.Handler {
	// An absent value is not null: it is refused.
	return s.desk.Route(adminreq.Input{Param: "key", ID: preferenceKey(), Body: reqin.Shape(field("value", reqin.Any()))}, func(c *call) error {
		if !c.Body.Has("value") {
			return coded(http.StatusBadRequest, "VALIDATION_ERROR", "value", "invalid request")
		}
		text, err := adminreq.Encoded(c.Body.Value("value"))
		if err != nil {
			return err
		}
		if len(text) > maxPreference {
			return refuse(http.StatusBadRequest, "preference too large")
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, `insert into admin_preference (store_id, admin_user_id, key, value, updated_at) values ($1, $2, $3, $4::text::jsonb, now())
				on conflict (store_id, admin_user_id, key) do update set value = excluded.value, updated_at = now()`, tx.StoreID(), c.Admin.ID, c.ID, text)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("key", c.ID), kv("value", c.Body.Value("value"))})
	})
}
