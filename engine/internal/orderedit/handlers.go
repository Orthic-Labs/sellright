package orderedit

import (
	"errors"
	"math"
	"net/http"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/checkoutrules"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds/input"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
)

// The handlers serve the order-edit routes of the admin API, behind its middleware. Input is checked before the
// permission, as the source does.

func (s *Service) staff(r *http.Request, write bool) (*auth.AdminPrincipal, *auth.StoreAccess, error) {
	admin, _, err := s.Auth.RequireAdmin(r)
	if err != nil {
		return nil, nil, err
	}
	st, err := auth.RequireStore(admin, r)
	if err == nil && write {
		err = auth.RequireWrite(st)
	}
	return admin, st, err
}

// answer writes the result, or a refusal with its facts beside the error.
func answer(w http.ResponseWriter, r *http.Request, v any, err error) error {
	var known *Error
	var money *reservation.ReconciliationRequiredError
	switch {
	case err == nil:
		return httpx.WriteJSON(w, http.StatusOK, v)
	case errors.As(err, &money):
		return httpx.NewError(http.StatusConflict, reservation.ReconciliationRequiredCode, err.Error())
	case !errors.As(err, &known):
		return err
	case known.Extra == nil:
		return httpx.NewError(known.Status, known.Code, known.Message)
	}
	return writeFacts(w, r, known, "")
}

func writeFacts(w http.ResponseWriter, r *http.Request, e *Error, param string) error {
	fields := map[string]string{"code": e.Code, "message": e.Message, "requestId": httpx.RequestID(r.Context())}
	if param != "" {
		fields["param"] = param
	}
	return httpx.WriteJSON(w, e.Status, append(slices.Clone(e.Extra), jsval.Field{Key: "error", Value: fields}))
}

// Context is GET /v1/admin/orders/{code}/edit/context.
func (s *Service) Context(w http.ResponseWriter, r *http.Request) error {
	_, st, err := s.staff(r, false)
	if err != nil {
		return err
	}
	v, err := s.LoadContext(r.Context(), st.StoreID, r.PathValue("code"))
	return answer(w, r, v, err)
}

// Variants is GET /v1/admin/orders/{code}/edit/variants.
func (s *Service) Variants(w http.ResponseWriter, r *http.Request) error {
	q := jsnum.Trim(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(q); n < 1 || n > 100 {
		return input.Invalid("q")
	}
	_, st, err := s.staff(r, false)
	if err != nil {
		return err
	}
	items, err := s.SearchVariants(r.Context(), st.StoreID, q)
	return answer(w, r, map[string]any{"items": items}, err)
}

// PreviewEdit is POST /v1/admin/orders/{code}/edit/preview. It writes nothing.
func (s *Service) PreviewEdit(w http.ResponseWriter, r *http.Request) error {
	f, err := body(r)
	if err != nil {
		return err
	}
	ops, options := f.ops(0), f.pricing()
	if err := f.err(); err != nil {
		return err
	}
	_, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	v, err := s.Preview(r.Context(), st.StoreID, r.PathValue("code"), ops, options)
	return answer(w, r, v, err)
}

var hashShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (f *fields) reason() *string {
	return f.text("reason", bounds{hi: 1000, trim: true, optional: true})
}

// CommitEdit is POST /v1/admin/orders/{code}/edit/commit.
func (s *Service) CommitEdit(w http.ResponseWriter, r *http.Request) error {
	f, err := body(r)
	if err != nil {
		return err
	}
	in := Commit{Code: r.PathValue("code"), Ops: f.ops(1), Options: f.pricing()}
	in.ExpectedGrandTotal = value(f.integer("expectedGrandTotal", false, math.MinInt64, math.MaxInt64))
	in.ExpectedBalance = f.integer("expectedBalance", true, math.MinInt64, math.MaxInt64)
	in.AcceptanceHash = f.text("previewAcceptanceHash", bounds{optional: true, shape: hashShape})
	in.IdempotencyKey = value(f.text("idempotencyKey", bounds{lo: 1, hi: 200}))
	if v, given := f.in["settlement"]; given {
		in.Settlement = readSettlement(f.child("settlement", v))
	}
	in.Notify = or(f.flag("notifyCustomer"), true)
	in.Reason = f.reason()
	if err := f.err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	if in.Settlement != nil {
		if in.Settlement.Type == refundNow {
			if err := auth.RequirePermission(st, "refunds"); err != nil {
				return err
			}
		}
		// Money leaving the store, and money said to have arrived, need a person's word.
		if in.Settlement.Type == refundNow || in.Settlement.Type == recordPayment {
			if err := auth.RequireHuman(admin); err != nil {
				return err
			}
		}
	}
	in.StoreID, in.StoreSlug, in.Actor, in.Principal = st.StoreID, st.Slug, admin.Email, settlement.ActorKind(admin.Kind)
	v, err := s.Commit(r.Context(), in)
	return answer(w, r, v, err)
}

// PutAddress is PUT /v1/admin/orders/{code}/address.
func (s *Service) PutAddress(w http.ResponseWriter, r *http.Request) error {
	f, err := body(r)
	if err != nil {
		return err
	}
	in := AddressSave{Code: r.PathValue("code"), Kind: f.option("kind", "shipping", "billing")}
	a := readAddressInput(f.child("address", f.in["address"]))
	in.SaveToBook = value(f.flag("saveToAddressBook"))
	in.Reason = f.reason()
	if err := f.err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true)
	if err != nil {
		return err
	}
	given := checkoutrules.Address{"line1": a.Line1, "city": a.City, "country": a.Country}
	for name, v := range map[string]*string{"fullName": a.FullName, "line2": a.Line2, "province": a.Province, "postalCode": a.PostalCode, "phone": a.Phone} {
		if v != nil {
			given[name] = *v
		}
	}
	shipping, billing := given, checkoutrules.Address(nil)
	if in.Kind == "billing" {
		shipping, billing = nil, given
	}
	if bad := checkoutrules.CheckAddresses(shipping, billing); len(bad) > 0 {
		param, message := bad.First()
		return writeFacts(w, r, &Error{Status: http.StatusBadRequest, Code: "INVALID_ADDRESS", Message: message, Extra: jsval.Fields{{Key: "fields", Value: bad}}}, param)
	}
	in.StoreID, in.Actor, in.Address = st.StoreID, admin.Email, normalizeAddress(a)
	v, err := s.SaveAddress(r.Context(), in)
	return answer(w, r, v, err)
}

// RetryEditRefund is POST /v1/admin/orders/{code}/edit/{editId}/refund.
func (s *Service) RetryEditRefund(w http.ResponseWriter, r *http.Request) error {
	in := Retry{Code: r.PathValue("code"), EditID: r.PathValue("editId")}
	if !input.UUID.MatchString(in.EditID) {
		return input.Invalid("editId")
	}
	f, err := body(r)
	if err != nil {
		return err
	}
	in.Credit = f.option("action", "retry", "credit") == "credit"
	in.PaymentID = f.text("paymentId", bounds{optional: true, shape: input.UUID})
	if err := f.err(); err != nil {
		return err
	}
	admin, st, err := s.staff(r, true)
	if err == nil {
		err = auth.RequirePermission(st, "refunds")
	}
	if err != nil {
		return err
	}
	in.StoreID, in.Actor = st.StoreID, admin.Email
	v, err := s.RetryRefund(r.Context(), in)
	return answer(w, r, v, err)
}
