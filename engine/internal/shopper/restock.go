package shopper

import (
	"context"
	"net/http"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// A restock request asks for one mail when one variant is available again. A trigger on stock records every return of
// availability in restock_event, whoever wrote the stock; the sweep turns those events into mail. Moving a request from
// pending to notified is what keeps it to one mail.

var restockBody = reqin.Shape(reqin.Field{Name: "variantId", Type: reqin.Optional(reqin.String(reqin.UUID()))}, reqin.Field{Name: "productId", Type: reqin.Optional(reqin.String(reqin.UUID()))},
	reqin.Field{Name: "email", Type: trimmedEmail(320)}, optional("turnstileToken"), optional("honeypot"), optional("website")).
	With(reqin.Refine(func(v any) bool {
		o := v.(*reqin.Object)
		return (o.Text("variantId") != "") != (o.Text("productId") != "")
	}, "exactly one of variantId or productId is required", "variantId"))

const available = "greatest(coalesce(k.on_hand, 0) + coalesce(k.incoming, 0) - coalesce(k.allocated, 0), 0)"

// RequestRestock is POST /v1/shop/restock-request. A product stands for each of its variants that is out of stock now, and
// each is mailed on its own. An item that can be bought needs no request.
func (s *Service) RequestRestock(w http.ResponseWriter, r *http.Request) error {
	in, err := reqin.Body(r, restockBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if in.Text("honeypot") != "" || in.Text("website") != "" {
		return httpx.WriteJSON(w, http.StatusOK, done{true})
	}
	ip := s.ClientIP(r)
	if err := s.throttle(r.Context(), "restock", ip, 10, tooMany("requests")); err != nil {
		return err
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		return errSecurity()
	}
	column, id, missing := "v.id", in.Text("variantId"), fail(http.StatusNotFound, "VARIANT_NOT_FOUND", "variant not found")
	if id == "" {
		column, id, missing = "p.id", in.Text("productId"), fail(http.StatusNotFound, "PRODUCT_NOT_FOUND", "product not found")
	}
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		const from = " FROM product_variant v JOIN product p ON p.id = v.product_id AND p.deleted_at IS NULL LEFT JOIN stock k ON k.variant_id = v.id WHERE v.store_id = $1 AND v.deleted_at IS NULL AND v.enabled AND "
		var found bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1"+from+column+" = $2)", st.ID, id).Scan(&found); err != nil {
			return err
		}
		if !found {
			return missing
		}
		_, err := tx.Exec(ctx, "INSERT INTO restock_request (store_id, variant_id, email, product_name, variant_name, product_slug, source) SELECT $1, v.id, $3, p.name, v.name, p.slug, 'storefront'"+
			from+column+" = $2 AND "+available+" <= 0 ON CONFLICT DO NOTHING", st.ID, id, jsnum.Lower(jsnum.Trim(in.Text("email"))))
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// CancelRestock is POST /v1/shop/restock-request/cancel/{token}. The page is the same for a token nobody has.
func (s *Service) CancelRestock(w http.ResponseWriter, r *http.Request) error {
	token, err := capability(r)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if st, err := s.StoreFor(r); err == nil {
		if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE restock_request SET status = 'canceled', updated_at = now() WHERE token = $1 AND store_id = $2 AND status = 'pending'", token, st.ID)
			return err
		}); err != nil {
			return err
		}
	}
	return s.page(w, http.StatusOK, "Canceled", "Your notification request has been canceled. You can close this tab.")
}

type waiting struct {
	id, email, product, variant, slug, token string
	group                                    *string
}

// The claims of notify. Leaving the state it looks for is what keeps a second run from mailing anybody again.
// The rows are chosen in an ARRAY, which runs once: under IN the planner may run the choice again per row, and each run
// takes LIMIT more rows.
const (
	claimRequests = `UPDATE restock_request SET status = 'notified', notified_at = now(), updated_at = now() WHERE store_id = $1 AND variant_id = $2 AND status = 'pending'
		RETURNING id::text, email, product_name, variant_name, product_slug, token::text, NULL::text`
	claimSomeRequests = `UPDATE restock_request SET status = 'notified', notified_at = now(), updated_at = now() WHERE id = ANY(ARRAY(SELECT id FROM restock_request
		WHERE store_id = $1 AND variant_id = $2 AND status = 'pending' ORDER BY created_at, id LIMIT $3 FOR UPDATE SKIP LOCKED))
		RETURNING id::text, email, product_name, variant_name, product_slug, token::text, NULL::text`
	claimSubscribers = `UPDATE subscriber SET status = 'unsubscribed', unsubscribed_at = now(), updated_at = now() WHERE store_id = $1 AND kind = 'waitlist' AND topic = $2 AND status = 'confirmed'
		RETURNING id::text, email, '', '', '', '', signup_group`
	claimSomeSubscribers = `UPDATE subscriber SET status = 'unsubscribed', unsubscribed_at = now(), updated_at = now() WHERE id = ANY(ARRAY(SELECT id FROM subscriber
		WHERE store_id = $1 AND kind = 'waitlist' AND topic = $2 AND status = 'confirmed' ORDER BY created_at, id LIMIT $3 FOR UPDATE SKIP LOCKED))
		RETURNING id::text, email, '', '', '', '', signup_group`
)

// notify mails everybody who waits for a variant, if it can be bought now. rows 0 takes them all; otherwise at most rows
// per list, and the variant is queued again when a list may hold more.
func (s *Service) notify(ctx context.Context, tx *tenancy.Tx, st *stores.Store, variantID string, rows int) (int, error) {
	var n int64
	var variant, product, slug string
	var app *string
	err := tx.QueryRow(ctx, "SELECT "+available+", v.name, v.app_key, p.name, p.slug FROM product_variant v JOIN product p ON p.id = v.product_id LEFT JOIN stock k ON k.variant_id = v.id WHERE v.store_id = $1 AND v.id = $2 AND v.deleted_at IS NULL LIMIT 1",
		st.ID, variantID).Scan(&n, &variant, &app, &product, &slug)
	if tenancy.NoRows(err) || err == nil && n <= 0 {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	appKey := ""
	if app != nil {
		appKey = *app
	}
	from := mail.ForApp(s.cfg.Mail, st.Name, appKey)
	base, seo := trimSlash(from.StorefrontURL), content.SEOFor(st)
	send := func(to waiting, cancel string) error {
		page := base + seo.ProductPath(to.slug)
		if cancel == "" {
			cancel = page
		}
		return from.Send(ctx, tx, "restock_notify", to.email, "", from.BackInStock(to.product, to.variant, page, cancel))
	}
	claim := func(all, some, key string) ([]waiting, error) {
		sql, args := all, []any{st.ID, key}
		if rows > 0 {
			sql, args = some, append(args, rows)
		}
		return collect(ctx, tx, func(scan func(...any) error) (x waiting, err error) {
			return x, scan(&x.id, &x.email, &x.product, &x.variant, &x.slug, &x.token, &x.group)
		}, sql, args...)
	}
	requests, err := claim(claimRequests, claimSomeRequests, variantID)
	if err != nil {
		return 0, err
	}
	for _, x := range requests {
		if err := send(x, base+"/v1/shop/restock-request/cancel/"+x.token); err != nil {
			return 0, err
		}
	}
	// The older waiting list keeps its entries among the subscribers. Only confirmed ones consented; this mail uses them up.
	subscribers, err := claim(claimSubscribers, claimSomeSubscribers, "restock:"+variantID)
	if err != nil {
		return 0, err
	}
	// An imported signup for a product has a row per variant in one group. It asked once, so one mail ends the group.
	var groups []string
	mailed := 0
	for _, x := range subscribers {
		if x.group != nil {
			if slices.Contains(groups, *x.group) {
				continue
			}
			groups = append(groups, *x.group)
		}
		x.product, x.variant, x.slug = product, variant, slug
		if err := send(x, ""); err != nil {
			return 0, err
		}
		mailed++
	}
	if len(groups) > 0 {
		if _, err := tx.Exec(ctx, "UPDATE subscriber SET status = 'unsubscribed', unsubscribed_at = now(), updated_at = now() WHERE store_id = $1 AND kind = 'waitlist' AND status = 'confirmed' AND signup_group = ANY($2::text[])", st.ID, groups); err != nil {
			return 0, err
		}
	}
	if rows > 0 && (len(requests) >= rows || len(subscribers) >= rows) {
		if _, err := tx.Exec(ctx, "INSERT INTO restock_event (store_id, variant_id) VALUES ($1, $2) ON CONFLICT (variant_id) WHERE processed_at IS NULL DO NOTHING", st.ID, variantID); err != nil {
			return 0, err
		}
	}
	return len(requests) + mailed, nil
}

// NotifyRestock mails everybody who waits for a variant, in a transaction of its own. It does nothing while the variant is
// not available, so it is safe after any stock write.
func (s *Service) NotifyRestock(ctx context.Context, storeID, variantID string) (n int, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		st, err := storeRow(ctx, tx)
		if err != nil || st == nil {
			return err
		}
		n, err = s.notify(ctx, tx, st, variantID, 0)
		return err
	})
	return n, err
}

const (
	eventsPerPass  = 20
	rowsPerVariant = 200
)

// SweepRestock drains one store's restock events, at most limit of them, in small transactions: a crash loses neither the
// event nor its mail, and no transaction spans a long waiting list.
func (s *Service) SweepRestock(ctx context.Context, storeID string, limit int) (events, notified int, err error) {
	limit = min(max(1, limit), 1000)
	for events < limit {
		take, claimed, mailed := min(eventsPerPass, limit-events), 0, 0
		if err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
			st, err := storeRow(ctx, tx)
			if err != nil || st == nil {
				return err
			}
			mailed = 0
			variants, err := collect(ctx, tx, func(scan func(...any) error) (id string, err error) { return id, scan(&id) },
				`UPDATE restock_event SET processed_at = now() WHERE id = ANY(ARRAY(SELECT id FROM restock_event WHERE store_id = $1 AND processed_at IS NULL ORDER BY created_at, id LIMIT $2 FOR UPDATE SKIP LOCKED))
				RETURNING variant_id::text`, storeID, take)
			if err != nil {
				return err
			}
			claimed = len(variants)
			slices.Sort(variants)
			for _, id := range slices.Compact(variants) {
				n, err := s.notify(ctx, tx, st, id, rowsPerVariant)
				if err != nil {
					return err
				}
				mailed += n
			}
			return nil
		}); err != nil {
			return events, notified, err
		}
		events, notified = events+claimed, notified+mailed
		if claimed < take {
			break
		}
	}
	return events, notified, nil
}
