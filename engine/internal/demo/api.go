package demo

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Only file metadata comes back from the engine; cookies, caching and security headers are the demo's own.
var forwardedHeaders = []string{"Content-Type", "Content-Disposition", "Content-Length", "X-Export-Rows", "X-Export-Capped"}

var commitPath = re(`^/v1/admin/orders/` + idPat + `/edit/commit$`)

// cartLinesOf reads the visitor's cart from the engine. found is false once the refusal has been written.
func (d *Demo) cartLinesOf(ctx context.Context, w http.ResponseWriter, v *visitor, token string) (lines []any, found bool, err error) {
	r := d.call(ctx, v, "/v1/shop/cart/"+token, "GET", nil, nil)
	if !r.ok() {
		return nil, false, fail(w, r.status, "Demo cart not found")
	}
	cart, err := parseJSON(r.body.Bytes())
	if err != nil {
		return nil, false, err
	}
	lines, ok := get(cart, "lines").([]any)
	if !ok {
		return nil, false, errors.New("demo: a cart without lines")
	}
	return lines, true, nil
}

// apiRequest passes one listed request to the engine as this visitor.
func (d *Demo) apiRequest(ctx context.Context, w http.ResponseWriter, r *http.Request, u target, h headers, v *visitor, bearer bool, csrf string) error {
	method := r.Method
	mutation := method != "GET" && method != "HEAD"
	if v == nil {
		return fail(w, 401, "Sign in with the demo admin/admin credentials, or open the storefront to start again.")
	}
	if !interactiveRequest(method, u.path) {
		return fail(w, 403, "This operation is unavailable in the isolated demo")
	}
	var body any
	if mutation {
		data, small, err := readBody(r, 12000)
		if err != nil {
			return err
		}
		if !small {
			return fail(w, 413, "Request too large")
		}
		if body, err = parseBody(data); err != nil {
			return err
		}
		if !interactiveBody(u.path, body) {
			return fail(w, 400, "Only bounded demo data is accepted")
		}
	}
	defer d.locks.lock(v.id)()
	if mutation {
		if err := d.bounded(ctx, v); err != nil {
			return err
		}
	}
	// The client's own tenant, credential and cookie headers are never copied.
	headers := map[string]string{}
	switch {
	case bearer:
		headers["authorization"] = "Bearer " + v.token
	default:
		headers["cookie"] = "sr_admin=" + v.token + "; sr_csrf=" + csrf
		if csrf != "" {
			headers["x-csrf-token"] = csrf
		}
	}
	if key, _ := h("idempotency-key"); key != "" {
		if runes := []rune(key); len(runes) > 100 {
			key = string(runes[:100])
		}
		headers["idempotency-key"] = key
	}
	if u.path == "/v1/shop/cart/estimate" {
		lines, found, err := d.cartLinesOf(ctx, w, v, jsString(get(body, "cartToken")))
		if !found {
			return err
		}
		var calculator []byte
		err = d.scoped(ctx, v.id, func(ctx context.Context, tx *tenancy.Tx) error {
			err := tx.QueryRow(ctx, "SELECT calculator FROM shipping_method WHERE store_id=$1 AND code=$2", v.id, get(body, "shippingMethodCode")).Scan(&calculator)
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		})
		if err != nil {
			return err
		}
		if calculator == nil {
			return fail(w, 400, "Unknown delivery method")
		}
		rate, err := parseJSON(calculator)
		if err != nil {
			return err
		}
		body = newObject("items", cartItems(lines), "shipping", get(rate, "flat"), "couponCode", get(body, "couponCode"), "shipCountry", "US")
	}
	// An order edit never notifies the made-up customer: the admin asks to by default, so it is overridden.
	if commitPath.MatchString(u.path) {
		o := body.(*object).clone()
		o.set("notifyCustomer", false)
		body = o
	}
	checkout := u.path == "/v1/shop/checkout"
	if checkout {
		if headers["idempotency-key"] == "" {
			return fail(w, 400, "Checkout idempotency key required")
		}
		lines, found, err := d.cartLinesOf(ctx, w, v, jsString(get(body, "cartToken")))
		if !found {
			return err
		}
		body = checkoutBody(body.(*object), lines)
	}
	response := d.call(ctx, v, u.path+u.search, method, body, headers)
	for _, name := range forwardedHeaders {
		if values := response.sent.Values(name); len(values) > 0 {
			w.Header().Set(name, strings.Join(values, ", "))
		}
	}
	out := response.body.Bytes()
	if checkout && response.ok() {
		data, err := parseJSON(out)
		if err != nil {
			return err
		}
		order, ok := data.(*object)
		if !ok {
			return errors.New("demo: checkout answered no order")
		}
		code, _ := get(order, "code").(string)
		state, err := d.settle(ctx, v, code)
		if err != nil {
			return err
		}
		order.set("state", state)
		order.set("simulated", true)
		out = stringify(order)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Del("Content-Length") // the rewritten JSON has other bytes
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header()["Content-Type"] = nil
	}
	w.WriteHeader(response.status)
	_, _ = w.Write(out) // HEAD: net/http drops the body
	return nil
}
