package marketing

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// GiftCards is GET /v1/admin/gift-cards.
func (s *Service) GiftCards() adminreq.Handler {
	type card struct {
		ID      string  `json:"id"`
		Code    string  `json:"code"`
		Initial int64   `json:"initialBalance"`
		Balance int64   `json:"balance"`
		Enabled bool    `json:"enabled"`
		Expires *string `json:"expiresAt"`
		expires *time.Time
	}
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var items []card
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			items, err = adminreq.Scan(ctx, tx, func(g *card) []any { return []any{&g.ID, &g.Code, &g.Initial, &g.Balance, &g.Enabled, &g.expires} },
				"select id::text, code, initial_balance, balance, enabled, expires_at from gift_card order by created_at desc, id desc limit 200")
			return err
		}); err != nil {
			return err
		}
		for i := range items {
			items[i].Expires = jsval.ISOOrNil(items[i].expires)
			if c.Admin.Kind == auth.KindAgent || auth.RequireWrite(c.Store) != nil {
				items[i].Code = masked(items[i].Code)
			}
		}
		return c.OK(obj{kv("items", items)})
	})
}

// masked is what readers and agents see of a code: whoever has the whole of it can spend the card.
func masked(code string) string {
	if r := []rune(code); len(r) > 8 {
		return "••••" + string(r[len(r)-4:])
	}
	return "••••"
}

func newCardCode() string {
	h := strings.ToUpper(adminreq.RandomHex(6))
	return "GC-" + h[:4] + "-" + h[4:8] + "-" + h[8:]
}

// IssueGiftCard is POST /v1/admin/gift-cards. A card is money, so one that an agent issues waits for a person to enable it.
func (s *Service) IssueGiftCard() adminreq.Handler {
	body := reqin.Shape(field("balance", reqin.Int(reqin.AtLeast(0), reqin.AtMost(maxInt4))), field("code", reqin.Optional(adminreq.Text(1, 100))), field("expiresAt", reqin.Nullish(reqin.String(reqin.Max(64)))))
	return s.desk.Route(adminreq.Input{Body: body, May: []adminreq.May{adminreq.Permitted("giftcards")}}, func(c *call) error {
		expires, err := day(c.Body, "expiresAt")
		if err != nil {
			return err
		}
		code, enabled, balance := c.Body.Text("code"), c.Admin.Kind != auth.KindAgent, c.Body.Int("balance")
		if code == "" {
			code = newCardCode()
		}
		var id string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			// Codes are unique over all stores, so a card of another store takes its code too.
			err := tx.QueryRow(ctx, `insert into gift_card (store_id, code, initial_balance, balance, enabled, expires_at) values ($1, $2, $3, $3, $4, $5) on conflict (code) do nothing returning id::text`,
				tx.StoreID(), code, balance, enabled, expires).Scan(&id)
			if tenancy.NoRows(err) {
				return refuse(http.StatusConflict, "gift card code already exists")
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "insert into gift_card_transaction (store_id, gift_card_id, amount) values ($1, $2, $3)", tx.StoreID(), id, balance); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "gift_card", id, "issue", obj{kv("balance", balance), kv("enabled", enabled)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", id), kv("code", code)})
	})
}

// EditGiftCard is PATCH /v1/admin/gift-cards/{id}. Enabling a card or changing its balance takes a person; an agent may only
// disable one. With expectedBalance the change is made only to the balance the person saw, so a repeated one counts once.
func (s *Service) EditGiftCard() adminreq.Handler {
	in := managing(reqin.Shape(field("enabled", reqin.Optional(reqin.Bool())), field("adjust", reqin.Optional(reqin.Int(reqin.AtLeast(-100_000_000), reqin.AtMost(100_000_000)))), field("expectedBalance", reqin.Optional(reqin.Int(reqin.AtLeast(0))))))
	in.Param = "id"
	return s.desk.Route(in, func(c *call) error {
		if c.Body.Flag("enabled") || c.Body.Int("adjust") != 0 {
			if err := auth.RequireHuman(c.Admin); err != nil {
				return err
			}
		}
		var balance int64
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			// Checkout draws from the card under the same lock.
			var before int64
			var was bool
			if err := tx.QueryRow(ctx, "select balance, enabled from gift_card where id = $1 for update", c.ID).Scan(&before, &was); err != nil {
				return found(err, "gift card not found")
			}
			if c.Body.Has("expectedBalance") && before != c.Body.Int("expectedBalance") {
				return refuse(http.StatusConflict, "The balance changed since you opened it")
			}
			enabled := was
			if c.Body.Has("enabled") {
				enabled = c.Body.Flag("enabled")
			}
			if balance = max(0, before+c.Body.Int("adjust")); balance > maxInt4 {
				return refuse(http.StatusBadRequest, "gift card balance is too large")
			}
			if enabled == was && balance == before {
				return nil
			}
			if _, err := tx.Exec(ctx, "update gift_card set enabled = $2, balance = $3, updated_at = $4 where id = $1", c.ID, enabled, balance, s.nowMS()); err != nil {
				return err
			}
			if err := c.Audit(ctx, tx, "gift_card", c.ID, "update", obj{kv("before", obj{kv("enabled", was), kv("balance", before)}), kv("after", obj{kv("enabled", enabled), kv("balance", balance)})}); err != nil {
				return err
			}
			if balance == before {
				return nil
			}
			// The ledger holds what really changed, so that it adds up to the balance.
			_, err := tx.Exec(ctx, "insert into gift_card_transaction (store_id, gift_card_id, amount) values ($1, $2, $3)", tx.StoreID(), c.ID, balance-before)
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("id", c.ID), kv("balance", balance)})
	})
}
