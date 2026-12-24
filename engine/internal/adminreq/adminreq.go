// Package adminreq is the frame of an admin route: input first, then the credentials, the store and the role, then the work in
// the store's transaction, with its audit row.
package adminreq

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Handler answers one route or returns the error for the server to map.
type Handler = func(http.ResponseWriter, *http.Request) error

// Call is a request past its checks: the input is valid and the admin may do this in the store.
type Call struct {
	*http.Request
	W           http.ResponseWriter
	Admin       *auth.AdminPrincipal
	Store       *auth.StoreAccess
	ID          string // the path parameter Input.Param names
	Query, Body *reqin.Object
	Raw         *reqin.Object // the body with its undeclared fields; only with Input.Raw

	db *tenancy.DB
}

// May is one condition on the admin. Conditions are asked in order; the first refusal is the answer.
type May = func(*auth.AdminPrincipal, *auth.StoreAccess) error

func Write(_ *auth.AdminPrincipal, st *auth.StoreAccess) error  { return auth.RequireWrite(st) }
func Manage(_ *auth.AdminPrincipal, st *auth.StoreAccess) error { return auth.RequireManage(st) }
func Owner(_ *auth.AdminPrincipal, st *auth.StoreAccess) error  { return auth.RequireOwner(st) }
func Human(a *auth.AdminPrincipal, _ *auth.StoreAccess) error   { return auth.RequireHuman(a) }

// Permitted needs a permission; owners and managers have them all.
func Permitted(action string) May {
	return func(_ *auth.AdminPrincipal, st *auth.StoreAccess) error { return auth.RequirePermission(st, action) }
}

// Input is what a route takes.
type Input struct {
	Query, Body reqin.Type
	Param       string     // the path parameter that becomes Call.ID; "" for none
	ID          reqin.Type // of Param; nil accepts any text: a malformed id names no row
	Raw         bool       // the route keeps fields that Body does not declare
	May         []May
}

// Desk serves admin routes.
type Desk struct {
	DB   *tenancy.DB
	Auth *auth.Service
}

// Route checks the input before the credentials, as the TypeScript engine does; clients see which error comes first.
func (d Desk) Route(in Input, handle func(c *Call) error) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		c := &Call{Request: r, W: w, db: d.DB}
		var err error
		if in.Query != nil {
			if c.Query, err = reqin.Query(r, in.Query); err != nil {
				return reqin.AdminError(err)
			}
		}
		if in.Param != "" {
			t := in.ID
			if t == nil {
				t = reqin.String()
			}
			if c.ID, err = reqin.Param(r, in.Param, t); err != nil {
				return reqin.AdminError(err)
			}
		}
		if in.Raw {
			sent, err := io.ReadAll(r.Body)
			if err != nil {
				return err
			}
			r.Body = io.NopCloser(bytes.NewReader(sent))
			v, _ := reqin.Decode(sent) // Body refuses what does not decode
			c.Raw, _ = v.(*reqin.Object)
		}
		if in.Body != nil {
			if c.Body, err = reqin.Body(r, in.Body); err != nil {
				return reqin.AdminError(err)
			}
		}
		if c.Admin, _, err = d.Auth.RequireAdmin(r); err != nil {
			return err
		}
		if c.Store, err = auth.RequireStore(c.Admin, r); err != nil {
			return err
		}
		for _, may := range in.May {
			if err := may(c.Admin, c.Store); err != nil {
				return err
			}
		}
		return finish(w, r, handle(c))
	}
}

// Detailed is an error with fields beside the envelope's own, for example what the client should have sent.
type Detailed struct {
	Err   *httpx.Error
	Extra Obj
}

func (d *Detailed) Error() string { return d.Err.Message }

// finish writes a Detailed error and leaves every other to the server.
func finish(w http.ResponseWriter, r *http.Request, err error) error {
	var d *Detailed
	if !errors.As(err, &d) {
		return err
	}
	e := Obj{KV("code", d.Err.Code), KV("message", d.Err.Message)}
	if d.Err.Param != "" {
		e.Add("param", d.Err.Param)
	}
	if id := httpx.RequestID(r.Context()); id != "" {
		e.Add("requestId", id)
	}
	return httpx.WriteJSON(w, d.Err.Status, append(slices.Clip(d.Extra), KV("error", e)))
}

// Public wraps a route without a signed-in admin: input errors read as on every other admin route.
func Public(handle Handler) Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		return finish(w, r, reqin.AdminError(handle(w, r)))
	}
}

// Tx runs fn in a transaction of the call's store.
func (c *Call) Tx(fn func(ctx context.Context, tx *tenancy.Tx) error) error {
	return c.db.WithStore(c.Context(), c.Store.StoreID, fn)
}

func (c *Call) OK(v any) error { return httpx.WriteJSON(c.W, http.StatusOK, v) }

// Audit writes one audit row. A nil data or an empty state stays NULL.
func (c *Call) Audit(ctx context.Context, tx *tenancy.Tx, entity, id, action string, data any) error {
	return Audit(ctx, tx, Entry{Actor: c.Admin.Email, Entity: entity, EntityID: id, Action: action, Data: data})
}

// Entry is one audit row. An empty id or state is NULL.
type Entry struct {
	Actor, Entity, EntityID, Action, From, To string
	Data                                      any
	At                                        time.Time // zero: the database's clock
}

func Audit(ctx context.Context, tx *tenancy.Tx, e Entry) error {
	data, err := JSONOrNil(e.Data)
	if err != nil {
		return err
	}
	var at *time.Time
	if !e.At.IsZero() {
		at = &e.At
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data, at)
		VALUES ($1, $2, $3, nullif($4, ''), $5, nullif($6, ''), nullif($7, ''), $8::text::jsonb, coalesce($9, now()))`, tx.StoreID(), e.Actor, e.Entity, e.EntityID, e.Action, e.From, e.To, data, at)
	return err
}

// Refuse is an error the client sees. Its code comes from the message.
func Refuse(status int, message string) error { return httpx.NewError(status, "", message) }

func Coded(status int, code, param, message string) error {
	return &httpx.Error{Status: status, Code: code, Param: param, Message: message}
}

// SafeURL is an address an admin typed, in normal form. One that leads into this host's network, or nowhere, is the admin's
// error with its reason; what the name service said is not part of it.
func SafeURL(ctx context.Context, out *outbound.Client, raw string) (string, error) {
	u, err := out.AssertSafe(ctx, raw)
	switch {
	case err == nil:
		return u, nil
	case errors.Is(err, outbound.ErrUnresolved):
		return "", Refuse(http.StatusBadRequest, outbound.ErrUnresolved.Error())
	case strings.HasPrefix(err.Error(), "Outbound URL"):
		return "", Refuse(http.StatusBadRequest, err.Error())
	}
	return "", err
}

// ErrMissing ends a transaction whose row is not there; each route words its own 404 with Found.
var ErrMissing = errors.New("row not found")

func Found(err error, message string) error {
	if errors.Is(err, ErrMissing) {
		return Refuse(http.StatusNotFound, message)
	}
	return err
}

// OrElse is err, or other when there is none.
func OrElse(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// Obj is a JSON object with its keys in the order given.
type Obj = jsval.Fields

func KV(key string, value any) jsval.Field { return jsval.Field{Key: key, Value: value} }

// Fields copies the sent fields of o except names.
func Fields(o *reqin.Object, names ...string) Obj {
	out := Obj{}
	for _, k := range o.Keys() {
		if !slices.Contains(names, k) {
			out.Add(k, o.Value(k))
		}
	}
	return out
}

// Object is v as an object to change, or an empty one.
func Object(v any) Obj {
	switch v := v.(type) {
	case *reqin.Object:
		return Fields(v)
	case Obj:
		return slices.Clone(v)
	}
	return Obj{}
}

// Value is the value of a key, or nil.
func Value(o Obj, key string) any {
	if i := index(o, key); i >= 0 {
		return o[i].Value
	}
	return nil
}

// At follows keys through decoded objects. Anything missing on the way is nil.
func At(v any, keys ...string) any {
	for _, k := range keys {
		v = Value(Object(v), k)
	}
	return v
}

// TextAt is At for a string, or "".
func TextAt(v any, keys ...string) string { s, _ := At(v, keys...).(string); return s }

// TextOrNil is At for a string that is there, even when it is empty.
func TextOrNil(v any, keys ...string) any {
	if s, ok := At(v, keys...).(string); ok {
		return s
	}
	return nil
}

func index(o Obj, key string) int {
	return slices.IndexFunc(o, func(f jsval.Field) bool { return f.Key == key })
}

// Set gives a key a value where it stands, or adds it at the end.
func Set(o Obj, key string, v any) Obj {
	if i := index(o, key); i >= 0 {
		o = slices.Clone(o)
		o[i].Value = v
		return o
	}
	return append(slices.Clip(o), KV(key, v))
}

func Drop(o Obj, key string) Obj {
	return slices.DeleteFunc(slices.Clone(o), func(f jsval.Field) bool { return f.Key == key })
}

// Merge sets every field of more in o.
func Merge(o, more Obj) Obj {
	for _, f := range more {
		o = Set(o, f.Key, f.Value)
	}
	return o
}

func Encoded(v any) (string, error) { b, err := jsonx.Marshal(v); return string(b), err }

// JSONOrNil is v as a parameter for $n::text::jsonb. nil stays NULL.
func JSONOrNil(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	text, err := Encoded(v)
	return &text, err
}

// Scan collects rows; the result is never nil, so that it prints as [].
func Scan[T any](ctx context.Context, tx *tenancy.Tx, into func(*T) []any, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var v T
		if err := rows.Scan(into(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Exists reports whether sql, a "select 1 ...", finds a row.
func Exists(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (bool, error) {
	var one int
	err := tx.QueryRow(ctx, sql, args...).Scan(&one)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return err == nil, err
}

// Column is one database column a sent field may change. Cast is empty for a plain value.
type Column struct{ Field, Name, Cast string }

const JSONB = "::text::jsonb"

// Changes builds "column = $n" for each sent field; a JSON value is bound as text. args holds the parameters before them.
func Changes(o *reqin.Object, columns []Column, args []any) ([]string, []any, error) {
	var sets []string
	for _, c := range columns {
		if !o.Has(c.Field) {
			continue
		}
		v := o.Value(c.Field)
		if c.Cast == JSONB {
			text, err := JSONOrNil(v)
			if err != nil {
				return nil, nil, err
			}
			v = text
		} else if list, ok := v.([]any); ok {
			v = Texts(list)
		}
		args = append(args, v)
		sets = append(sets, c.Name+" = $"+strconv.Itoa(len(args))+c.Cast)
	}
	return sets, args, nil
}

func Texts(list []any) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i], _ = v.(string)
	}
	return out
}

func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// CSVCell is one cell of a CSV file. A text that a spreadsheet would run as a formula gets an apostrophe.
func CSVCell(s string) string {
	if s != "" && strings.IndexByte("=+-@\t\r", s[0]) >= 0 {
		s = "'" + s
	}
	if strings.ContainsAny(s, "\",\r\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// The input types most routes use.

func Field(name string, t reqin.Type) reqin.Field { return reqin.Field{Name: name, Type: t} }

// Text is a string of low to high characters.
func Text(low, high int64) reqin.Type { return reqin.String(reqin.Min(low), reqin.Max(high)) }

// Trimmed is Text after trimming.
func Trimmed(low, high int64) reqin.Type {
	return reqin.String(reqin.Trim(), reqin.Min(low), reqin.Max(high))
}

// ISODate is new Date(s) for what the API takes as a time: an ISO date, or date and time with a zone. ok is false for others.
func ISODate(s string) (t time.Time, ok bool) {
	for _, layout := range []string{time.RFC3339Nano, time.DateOnly, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01", "2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Truncate(time.Millisecond), true
		}
	}
	return t, false
}
