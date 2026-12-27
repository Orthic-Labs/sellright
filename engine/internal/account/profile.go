package account

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func nullableText(hi int64) reqin.Type { return reqin.Nullish(reqin.String(reqin.Max(hi))) }

var (
	addressShape = reqin.Shape(reqin.Field{Name: "fullName", Type: nullableText(200)}, reqin.Field{Name: "line1", Type: reqin.String(reqin.Min(1), reqin.Max(200))},
		reqin.Field{Name: "line2", Type: nullableText(200)}, reqin.Field{Name: "city", Type: reqin.String(reqin.Min(1), reqin.Max(120))}, reqin.Field{Name: "province", Type: nullableText(120)},
		reqin.Field{Name: "postalCode", Type: nullableText(40)}, reqin.Field{Name: "country", Type: reqin.String(reqin.Min(2), reqin.Max(2))}, reqin.Field{Name: "phone", Type: nullableText(40)},
		reqin.Field{Name: "isDefaultShipping", Type: reqin.Optional(reqin.Bool())}, reqin.Field{Name: "isDefaultBilling", Type: reqin.Optional(reqin.Bool())})
	addressPatch = addressShape.Partial()
	profileBody  = reqin.Shape(reqin.Field{Name: "title", Type: nullableText(40)}, reqin.Field{Name: "firstName", Type: nullableText(120)}, reqin.Field{Name: "lastName", Type: nullableText(120)},
		reqin.Field{Name: "phone", Type: nullableText(40)})
	newPasswordBody = reqin.Shape(reqin.Field{Name: "currentPassword", Type: reqin.String(reqin.Min(1))}, reqin.Field{Name: "newPassword", Type: reqin.String(reqin.Min(8), reqin.Max(200))})
	guid            = reqin.String(reqin.GUID())
)

// collect reads every row of a query.
func collect[T any](ctx context.Context, tx *tenancy.Tx, scan func(scan func(...any) error) (T, error), sql string, args ...any) ([]T, error) {
	out := []T{}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

type draft struct {
	ID               string  `json:"id"`
	StoreID          string  `json:"storeId"`
	CustomerID       string  `json:"customerId"`
	SourceKey        string  `json:"sourceKey"`
	SourceID         string  `json:"sourceId"`
	SourceCustomerID string  `json:"sourceCustomerId"`
	SourceDigest     string  `json:"sourceDigest"`
	FullName         *string `json:"fullName"`
	Line1            *string `json:"line1"`
	Line2            *string `json:"line2"`
	City             *string `json:"city"`
	Province         *string `json:"province"`
	PostalCode       *string `json:"postalCode"`
	Phone            *string `json:"phone"`
	SourceCountryID  *string `json:"sourceCountryId"`
	CountryCode      *string `json:"countryCode"`
	Shipping         *bool   `json:"isDefaultShipping"`
	Billing          *bool   `json:"isDefaultBilling"`
}

func drafts(ctx context.Context, tx *tenancy.Tx, customerID string) ([]draft, error) {
	return collect(ctx, tx, func(scan func(...any) error) (d draft, err error) {
		return d, scan(&d.ID, &d.StoreID, &d.CustomerID, &d.SourceKey, &d.SourceID, &d.SourceCustomerID, &d.SourceDigest, &d.FullName, &d.Line1, &d.Line2, &d.City, &d.Province,
			&d.PostalCode, &d.Phone, &d.SourceCountryID, &d.CountryCode, &d.Shipping, &d.Billing)
	}, `SELECT id::text, store_id::text, customer_id::text, source_key, source_id, source_customer_id, source_digest, full_name, line1, line2, city, province, postal_code, phone,
		source_country_id, country_code, is_default_shipping, is_default_billing FROM customer_address_draft WHERE store_id = $1 AND customer_id = $2`, tx.StoreID(), customerID)
}

// Drafts is GET /v1/shop/account/address-drafts: imported addresses that lack something and cannot be used yet.
func (s *Service) Drafts(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var items []draft
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) (err error) {
		items, err = drafts(ctx, tx, c.ID)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, itemsOut[draft]{items})
}

func errDraft() error {
	return fail(http.StatusNotFound, "ADDRESS_DRAFT_NOT_FOUND", "address draft not found")
}

// owned reads the {id} of an owned row, the body if there is one, and the store.
func (s *Service) owned(r *http.Request, body reqin.Type) (id string, in *reqin.Object, st *stores.Store, err error) {
	if id, err = reqin.Param(r, "id", guid); err != nil {
		return "", nil, nil, err
	}
	if body != nil {
		if in, err = reqin.Body(r, body); err != nil {
			return "", nil, nil, err
		}
	}
	st, err = s.StoreFor(r)
	return id, in, st, err
}

type created struct {
	ID string `json:"id"`
}

// onlyDefault takes the default marks that in sets away from the customer's other addresses: with two of them, checkout would take
// whichever came first.
func onlyDefault(ctx context.Context, tx *tenancy.Tx, customerID, except string, in *reqin.Object) error {
	for _, f := range [][2]string{{"isDefaultShipping", "is_default_shipping"}, {"isDefaultBilling", "is_default_billing"}} {
		if !in.Flag(f[0]) {
			continue
		}
		if _, err := tx.Exec(ctx, "UPDATE address SET "+f[1]+" = false WHERE store_id = $1 AND customer_id = $2 AND "+f[1]+" AND id::text <> $3", tx.StoreID(), customerID, except); err != nil {
			return err
		}
	}
	return nil
}

func addAddress(ctx context.Context, tx *tenancy.Tx, customerID string, in *reqin.Object) (id string, err error) {
	if err := onlyDefault(ctx, tx, customerID, "", in); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `INSERT INTO address (store_id, customer_id, full_name, line1, line2, city, province, postal_code, country, phone, is_default_shipping, is_default_billing)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id::text`, tx.StoreID(), customerID, in.Ptr("fullName"), in.Text("line1"), in.Ptr("line2"), in.Text("city"),
		in.Ptr("province"), in.Ptr("postalCode"), jsval.Upper(in.Text("country")), in.Ptr("phone"), in.Flag("isDefaultShipping"), in.Flag("isDefaultBilling")).Scan(&id)
	return id, err
}

// withLockedOwner runs fn with the customer's commerce rows and then the customer row locked, the order erasure uses. The
// session is resolved again under the locks.
func (s *Service) withLockedOwner(r *http.Request, st *stores.Store, fn func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error) error {
	owner := ""
	if err := s.asCustomer(r, st, func(_ context.Context, _ *tenancy.Tx, c *auth.Customer) error { owner = c.ID; return nil }); err != nil {
		return err
	}
	return s.Locker.WithLockedSet(r.Context(), st.ID, []locks.Subject{locks.CustomerSubject{CustomerID: owner}}, func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
		locked, err := customer(ctx, tx, true, "id = $2", owner)
		if err != nil {
			return err
		}
		c, err := s.me(ctx, tx, r)
		if err != nil {
			return err
		}
		if locked == nil || c == nil || c.ID != owner {
			return unauthenticated()
		}
		return fn(ctx, tx, c)
	})
}

// CompleteDraft is POST /v1/shop/account/address-drafts/{id}/complete.
func (s *Service) CompleteDraft(w http.ResponseWriter, r *http.Request) error {
	id, in, st, err := s.owned(r, addressShape)
	if err != nil {
		return reqin.Answer(w, err)
	}
	var out created
	if err := s.withLockedOwner(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		n, err := tx.Exec(ctx, "DELETE FROM customer_address_draft WHERE store_id = $1 AND id = $2 AND customer_id = $3", st.ID, id, c.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return errDraft()
		}
		out.ID, err = addAddress(ctx, tx, c.ID, in)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, out)
}

// remove deletes an owned row with a statement that takes the store, the row and the customer.
func (s *Service) remove(w http.ResponseWriter, r *http.Request, statement string, missing error) error {
	id, _, st, err := s.owned(r, nil)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		n, err := tx.Exec(ctx, statement, st.ID, id, c.ID)
		if err == nil && n == 0 {
			err = missing
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// DeleteDraft is DELETE /v1/shop/account/address-drafts/{id}.
func (s *Service) DeleteDraft(w http.ResponseWriter, r *http.Request) error {
	return s.remove(w, r, "DELETE FROM customer_address_draft WHERE store_id = $1 AND id = $2 AND customer_id = $3", errDraft())
}

func errAddress() error { return fail(http.StatusNotFound, "ADDRESS_NOT_FOUND", "address not found") }

// DeleteAddress is DELETE /v1/shop/account/addresses/{id}.
func (s *Service) DeleteAddress(w http.ResponseWriter, r *http.Request) error {
	return s.remove(w, r, "DELETE FROM address WHERE store_id = $1 AND id = $2 AND customer_id = $3", errAddress())
}

type addressOut struct {
	ID         string  `json:"id"`
	FullName   *string `json:"fullName"`
	Line1      string  `json:"line1"`
	Line2      *string `json:"line2"`
	City       string  `json:"city"`
	Province   *string `json:"province"`
	PostalCode *string `json:"postalCode"`
	Country    string  `json:"country"`
	Phone      *string `json:"phone"`
	Shipping   bool    `json:"isDefaultShipping"`
	Billing    bool    `json:"isDefaultBilling"`
}

func addresses(ctx context.Context, tx *tenancy.Tx, customerID, order string) ([]addressOut, error) {
	return collect(ctx, tx, func(scan func(...any) error) (a addressOut, err error) {
		return a, scan(&a.ID, &a.FullName, &a.Line1, &a.Line2, &a.City, &a.Province, &a.PostalCode, &a.Country, &a.Phone, &a.Shipping, &a.Billing)
	}, `SELECT id::text, full_name, line1, line2, city, province, postal_code, country, phone, is_default_shipping, is_default_billing FROM address
		WHERE store_id = $1 AND customer_id = $2`+order, tx.StoreID(), customerID)
}

// Addresses is GET /v1/shop/account/addresses.
func (s *Service) Addresses(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	var items []addressOut
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) (err error) {
		items, err = addresses(ctx, tx, c.ID, " ORDER BY is_default_shipping DESC")
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, itemsOut[addressOut]{items})
}

// AddAddress is POST /v1/shop/account/addresses.
func (s *Service) AddAddress(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, addressShape)
	if err != nil {
		return reqin.Answer(w, err)
	}
	var out created
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) (err error) {
		out.ID, err = addAddress(ctx, tx, c.ID, in)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, out)
}

// sets builds an UPDATE's assignments. args already holds the arguments before them.
type sets struct {
	list []string
	args []any
}

func (a *sets) add(column string, value any) {
	a.args = append(a.args, value)
	a.list = append(a.list, fmt.Sprintf("%s = $%d", column, len(a.args)))
}

// UpdateAddress is PATCH /v1/shop/account/addresses/{id}. An empty patch answers ok without looking for the address.
func (s *Service) UpdateAddress(w http.ResponseWriter, r *http.Request) error {
	id, in, st, err := s.owned(r, addressPatch)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		patch := sets{args: []any{st.ID, id, c.ID}}
		for _, f := range [][2]string{{"fullName", "full_name"}, {"line1", "line1"}, {"line2", "line2"}, {"city", "city"}, {"province", "province"}, {"postalCode", "postal_code"}, {"phone", "phone"},
			{"isDefaultShipping", "is_default_shipping"}, {"isDefaultBilling", "is_default_billing"}} {
			if in.Has(f[0]) {
				patch.add(f[1], in.Value(f[0]))
			}
		}
		if in.Has("country") {
			patch.add("country", jsval.Upper(in.Text("country")))
		}
		if len(patch.list) == 0 {
			return nil
		}
		n, err := tx.Exec(ctx, "UPDATE address SET "+strings.Join(patch.list, ", ")+" WHERE store_id = $1 AND id = $2 AND customer_id = $3", patch.args...)
		if err == nil && n == 0 {
			err = errAddress()
		}
		if err != nil {
			return err
		}
		return onlyDefault(ctx, tx, c.ID, id, in)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// UpdateProfile is PATCH /v1/shop/account/me.
func (s *Service) UpdateProfile(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, profileBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	var out struct {
		ID        string  `json:"id"`
		Email     string  `json:"email"`
		Title     *string `json:"title"`
		FirstName *string `json:"firstName"`
		LastName  *string `json:"lastName"`
		Phone     *string `json:"phone"`
	}
	if err := s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error {
		patch := sets{args: []any{st.ID, c.ID}}
		patch.add("updated_at", now())
		if in.Has("title") { // blank clears it
			var title *string
			if t := jsnum.Trim(in.Text("title")); t != "" {
				title = &t
			}
			patch.add("title", title)
		}
		for _, f := range [][2]string{{"firstName", "first_name"}, {"lastName", "last_name"}, {"phone", "phone"}} {
			if in.Has(f[0]) {
				patch.add(f[1], in.Ptr(f[0]))
			}
		}
		err := tx.QueryRow(ctx, "UPDATE customer SET "+strings.Join(patch.list, ", ")+" WHERE store_id = $1 AND id = $2 RETURNING id::text, email, title, first_name, last_name, phone", patch.args...).
			Scan(&out.ID, &out.Email, &out.Title, &out.FirstName, &out.LastName, &out.Phone)
		if tenancy.NoRows(err) {
			return unauthenticated()
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// ChangePassword is POST /v1/shop/account/password. Every attempt counts per customer before the password is looked at, so
// that a held session cannot be used to guess it. The change ends every passkey and every other session.
func (s *Service) ChangePassword(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, newPasswordBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, sessionHash, owner := r.Context(), hash(auth.CustomerToken(r)), ""
	if err := s.asCustomer(r, st, func(_ context.Context, _ *tenancy.Tx, c *auth.Customer) error { owner = c.ID; return nil }); err != nil {
		return err
	}
	retry, err := s.Limiter.AttemptRetryAfter(ctx, s.ClientIP(r), "password-change:"+st.ID+":"+owner)
	if err != nil {
		return err
	}
	if retry > 0 {
		return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: limited(retry).Error(), RetryAfter: time.Duration(retry) * time.Second}
	}
	var before *row
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		before, err = customer(ctx, tx, false, "id = $2", owner)
		return err
	}); err != nil {
		return err
	}
	if before == nil {
		return errPassword("current password is incorrect")
	}
	right, err := s.verifyPassword(ctx, in.Text("currentPassword"), before.hash)
	if err != nil {
		return err
	}
	if !right {
		return errPassword("current password is incorrect")
	}
	hashed, err := s.hashPassword(ctx, in.Text("newPassword"))
	if err != nil {
		return err
	}
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := customer(ctx, tx, true, "id = $2", owner)
		if err != nil {
			return err
		}
		if c == nil {
			return unauthenticated()
		}
		if c.hash == nil || *c.hash != *before.hash {
			return fail(http.StatusConflict, "CREDENTIAL_CHANGED", "your password changed meanwhile — sign in again")
		}
		if live, err := liveSession(ctx, tx, owner, sessionHash); err != nil {
			return err
		} else if !live {
			return unauthenticated()
		}
		if _, err := tx.Exec(ctx, "UPDATE customer SET password_hash = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", st.ID, owner, hashed, now()); err != nil {
			return err
		}
		if err := deletePasskeys(ctx, tx, owner); err != nil {
			return err
		}
		if err := burnLinks(ctx, tx, owner); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "DELETE FROM session WHERE customer_id = $1 AND token_hash <> $2", owner, sessionHash)
		return err
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}
