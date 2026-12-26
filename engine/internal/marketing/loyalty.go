package marketing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func programIn(config obj) (money.LoyaltySettings, error) {
	raw, err := adminreq.Encoded(config)
	return money.LoyaltySettingsFromConfig(json.RawMessage(raw)), err
}

func program(ctx context.Context, tx *tenancy.Tx) (p money.LoyaltySettings, currency string, err error) {
	var raw json.RawMessage
	err = tx.QueryRow(ctx, "select config, currency from store where id = $1", tx.StoreID()).Scan(&raw, &currency)
	return money.LoyaltySettingsFromConfig(raw), currency, err
}

// LoyaltySettings is GET /v1/admin/loyalty/settings.
func (s *Service) LoyaltySettings() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var p money.LoyaltySettings
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) { p, _, err = program(ctx, tx); return err }); err != nil {
			return err
		}
		return c.OK(p)
	})
}

// instant is an ISO time in UTC with a day that exists.
const instant = `^(?:(?:\d\d[2468][048]|\d\d[13579][26]|\d\d0[48]|[02468][048]00|[13579][26]00)-02-29|\d{4}-(?:(?:0[13578]|1[02])-(?:0[1-9]|[12]\d|3[01])|(?:0[469]|11)-(?:0[1-9]|[12]\d|30)|(?:02)-(?:0[1-9]|1\d|2[0-8])))T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?Z$`

const idShape = `^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`

func loyaltyBody() reqin.Type {
	in := func(low, high int64) reqin.Type { return reqin.Int(reqin.AtLeast(low), reqin.AtMost(high)) }
	bonus := func(def int64) reqin.Type { return reqin.Default(in(0, 1_000_000), def) }
	multiplier := reqin.Shape(field("productId", reqin.String(reqin.Pattern(idShape))), field("multiplier", reqin.Number())).Strict().With(reqin.Refine(func(v any) bool {
		o, _ := v.(*reqin.Object)
		n, _ := o.Value("multiplier").(float64)
		return n >= 1 && n <= 100
	}, "multiplier must be between 1 and 100", "multiplier"))
	return reqin.Shape(field("enabled", reqin.Bool()), field("earnRatePerDollar", in(0, 10_000)), field("pointsPerDollarOff", in(1, 1_000_000)), field("minRedeemPoints", in(0, 100_000_000)),
		field("maxRedeemPercentOfSubtotal", reqin.Nullable(in(1, 100))), field("expiryDays", reqin.Nullable(in(1, 36_500))), field("reviewBonusPoints", bonus(25)),
		field("reviewBonusVerifiedOnly", reqin.Default(reqin.Bool(), true)), field("signupBonusPoints", bonus(0)), field("signupBonusSince", reqin.Default(reqin.Nullable(reqin.String(reqin.Pattern(instant))), nil)),
		field("firstOrderBonusPoints", bonus(0)), field("birthdayBonusPoints", bonus(0)), field("productMultipliers", reqin.Default(reqin.Array(multiplier, reqin.Max(200)), []any{})),
		field("expected", reqin.Any())).Strict()
}

// SetLoyaltySettings is PUT /v1/admin/loyalty/settings. The sign-up bonus pays only accounts made after it was switched on, so
// that moment is kept while it stays on.
func (s *Service) SetLoyaltySettings() adminreq.Handler {
	return s.desk.Route(adminreq.Input{Body: loyaltyBody(), May: []adminreq.May{adminreq.Write, adminreq.Manage}}, func(c *call) error {
		sent := adminreq.Drop(adminreq.Fields(c.Body), "expected")
		var before money.LoyaltySettings
		after, err := s.configs.Edit(c.Context(), c.Store.StoreID, adminreq.Edit{
			Change: func(config obj) obj {
				before, _ = programIn(config)
				since := c.Body.Value("signupBonusSince")
				switch {
				case c.Body.Int("signupBonusPoints") <= 0:
					since = nil
				case before.SignupBonusPoints > 0 && before.SignupBonusSince != nil && *before.SignupBonusSince != "":
					since = *before.SignupBonusSince
				case since == nil:
					since = jsval.ISO(s.now())
				}
				return adminreq.Set(config, "loyalty", adminreq.Set(sent, "signupBonusSince", since))
			},
			Record: func(ctx context.Context, tx *tenancy.Tx, _, _ obj) error {
				shown, err := adminreq.Encoded(before)
				if err != nil {
					return err
				}
				loaded, err := reqin.Decode([]byte(shown))
				if err != nil {
					return err
				}
				if err := adminreq.Unchanged(c.Body.Value("expected"), adminreq.Object(loaded)); err != nil {
					return err
				}
				return c.Audit(ctx, tx, "store", tx.StoreID(), "settings_update", obj{kv("section", "loyalty"), kv("before", before), kv("after", sent)})
			},
		})
		if err != nil {
			return err
		}
		p, err := programIn(after)
		if err != nil {
			return err
		}
		return c.OK(p)
	})
}

const noCustomer = "customer not found"

func customerExists(ctx context.Context, tx *tenancy.Tx, id string) error {
	ok, err := adminreq.Exists(ctx, tx, "select 1 from customer where id = $1", id)
	return adminreq.OrElse(err, map[bool]error{false: refuse(http.StatusNotFound, noCustomer)}[ok])
}

func (s *Service) pointsOf(c *call) (out obj, err error) {
	err = c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
		if err := customerExists(ctx, tx, c.ID); err != nil {
			return err
		}
		p, _, err := program(ctx, tx)
		if err != nil {
			return err
		}
		b, err := loyalty.Balance(ctx, tx, c.ID, s.now())
		if err != nil {
			return err
		}
		rows, err := loyalty.Page(ctx, tx, c.ID, 200, nil)
		if err != nil {
			return err
		}
		ledger, reversed, about := make([]obj, len(rows)), map[string]bool{}, make([]any, len(rows))
		for i, r := range rows {
			if len(r.Metadata) > 0 {
				if about[i], err = reqin.Decode(r.Metadata); err != nil {
					return err
				}
			}
			reversed[adminreq.TextAt(about[i], "reversesLedgerId")] = true
		}
		for i, r := range rows {
			ledger[i] = obj{kv("id", r.ID), kv("kind", r.Kind), kv("points", r.Points), kv("shortfall", r.Shortfall), kv("reason", r.Reason), kv("actor", r.Actor), kv("expiresAt", jsval.ISOOrNil(r.ExpiresAt)),
				kv("createdAt", jsval.ISO(r.CreatedAt)), kv("orderCode", r.OrderCode), kv("rule", adminreq.At(about[i], "rule")), kv("reversible", r.Kind == "bonus" && !reversed[r.ID])}
		}
		out = obj{kv("customerId", c.ID), kv("enabled", p.Enabled), kv("balance", b.Balance), kv("available", b.Available), kv("pendingExpiry", b.PendingExpiry),
			kv("availableValue", money.PointsToCents(b.Available, p.PointsPerDollarOff)), kv("ledger", ledger)}
		return nil
	})
	return out, err
}

// CustomerPoints is GET /v1/admin/customers/{id}/loyalty.
func (s *Service) CustomerPoints() adminreq.Handler {
	return s.desk.Route(adminreq.Input{Param: "id", ID: reqin.String(reqin.Pattern(idShape))}, func(c *call) error {
		out, err := s.pointsOf(c)
		if err != nil {
			return err
		}
		return c.OK(out)
	})
}

func pointsRoute(body reqin.Type) adminreq.Input {
	return adminreq.Input{Param: "id", ID: reqin.String(reqin.Pattern(idShape)), Body: body, May: []adminreq.May{adminreq.Write, adminreq.Permitted("loyalty")}}
}

// AdjustPoints is POST /v1/admin/customers/{id}/loyalty/adjust.
func (s *Service) AdjustPoints() adminreq.Handler {
	body := reqin.Shape(field("points", nonZero(100_000_000)), field("reason", adminreq.Trimmed(3, 500)), field("idempotencyKey", reqin.Optional(adminreq.Text(8, 200))))
	return s.desk.Route(pointsRoute(body), func(c *call) error {
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error { return customerExists(ctx, tx, c.ID) }); err != nil {
			return err
		}
		points, reason := c.Body.Int("points"), c.Body.Text("reason")
		var refused *loyalty.AdjustError
		// The customer's held-back order points are part of the lock: they settle first, and a checkout that spends points waits.
		err := s.Locker.WithLockedSet(c.Context(), c.Store.StoreID, []locks.Subject{locks.LoyaltySubject{CustomerID: c.ID}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			refused = nil
			if err := customerExists(ctx, tx, c.ID); err != nil {
				return err
			}
			p, _, err := program(ctx, tx)
			if err != nil {
				return err
			}
			id, now, err := s.Loyalty.Adjust(ctx, tx, loyalty.Adjustment{CustomerID: c.ID, Points: points, Reason: reason, Actor: c.Admin.Email, IdempotencyKey: c.Body.Text("idempotencyKey"), ExpiryDays: p.ExpiryDays})
			if errors.As(err, &refused) {
				return nil // points that expired on the way stay written off
			}
			if err != nil || id == "" { // "" is a repeated key
				return err
			}
			return c.Audit(ctx, tx, "customer", c.ID, "loyalty_adjust", obj{kv("ledgerId", id), kv("points", points), kv("reason", reason), kv("balanceAfter", now.Balance)})
		})
		if errors.Is(err, locks.ErrUnstable) {
			return refuse(http.StatusConflict, "loyalty account is busy, retry shortly")
		}
		if err != nil {
			return err
		}
		if refused != nil {
			return coded(http.StatusConflict, "LOYALTY_ADJUST_REFUSED", "", refused.Message)
		}
		out, err := s.pointsOf(c)
		if err != nil {
			return err
		}
		return c.OK(out)
	})
}

// ReverseBonus is POST /v1/admin/loyalty/ledger/{id}/reverse. It takes back what the customer still has of the bonus.
func (s *Service) ReverseBonus() adminreq.Handler {
	return s.desk.Route(pointsRoute(reqin.Shape(field("reason", adminreq.Trimmed(3, 500)))), func(c *call) error {
		reason := c.Body.Text("reason")
		var reversed, shortfall int64
		var refused *loyalty.ReverseError
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			var known bool
			var err error
			reversed, shortfall, known, err = s.Loyalty.ReverseBonus(ctx, tx, c.ID, c.Admin.Email, reason)
			if errors.As(err, &refused) {
				return nil
			}
			if err != nil {
				return err
			}
			if !known {
				return refuse(http.StatusNotFound, "ledger entry not found")
			}
			return c.Audit(ctx, tx, "loyalty_ledger", c.ID, "loyalty_bonus_reverse", obj{kv("reversed", reversed), kv("shortfall", shortfall), kv("reason", reason)})
		}); err != nil {
			return err
		}
		if refused != nil {
			return refuse(http.StatusConflict, refused.Message)
		}
		return c.OK(obj{kv("reversed", reversed), kv("shortfall", shortfall)})
	})
}

// LoyaltySummary is GET /v1/admin/loyalty/summary: what the program gave out, what it still owes, and that in money.
func (s *Service) LoyaltySummary() adminreq.Handler {
	type kind struct {
		Kind    string `json:"kind"`
		Points  int64  `json:"points"`
		Entries int64  `json:"entries"`
	}
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var p money.LoyaltySettings
		var currency string
		var issued, redeemed, restored, expired, removed, outstanding, issued30, redeemed30, holders int64
		var kinds []kind
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if p, currency, err = program(ctx, tx); err != nil {
				return err
			}
			if err = tx.QueryRow(ctx, `with l as (select *, kind in ('earn', 'import', 'bonus') or kind = 'adjust' and points > 0 as given, created_at > now() - interval '30 days' as fresh from loyalty_ledger where store_id = $1)
				select coalesce(sum(points) filter (where given), 0)::bigint, coalesce(-sum(points) filter (where kind = 'redeem'), 0)::bigint,
					coalesce(sum(points) filter (where kind = 'reverse' and reason = 'redeem_restore'), 0)::bigint, coalesce(-sum(points) filter (where kind = 'expire'), 0)::bigint,
					coalesce(-sum(points) filter (where kind = 'adjust' and points < 0 or kind = 'reverse' and reason <> 'redeem_restore'), 0)::bigint, coalesce(sum(points), 0)::bigint,
					coalesce(sum(points) filter (where given and fresh), 0)::bigint, coalesce(-sum(points) filter (where kind = 'redeem' and fresh), 0)::bigint,
					(select count(*) from (select 1 from l group by customer_id having sum(points) > 0) h) from l`, tx.StoreID()).
				Scan(&issued, &redeemed, &restored, &expired, &removed, &outstanding, &issued30, &redeemed30, &holders); err != nil {
				return err
			}
			kinds, err = adminreq.Scan(ctx, tx, func(k *kind) []any { return []any{&k.Kind, &k.Points, &k.Entries} },
				"select kind, sum(points)::bigint, count(*) from loyalty_ledger where store_id = $1 group by kind order by kind", tx.StoreID())
			return err
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("enabled", p.Enabled), kv("currency", currency), kv("pointsPerDollarOff", p.PointsPerDollarOff), kv("issued", issued), kv("redeemed", redeemed), kv("restored", restored),
			kv("expired", expired), kv("removed", removed), kv("outstanding", outstanding), kv("liabilityCents", money.PointsToCents(max(0, outstanding), p.PointsPerDollarOff)),
			kv("customersWithBalance", holders), kv("byKind", kinds), kv("last30Days", obj{kv("issued", issued30), kv("redeemed", redeemed30)})})
	})
}
