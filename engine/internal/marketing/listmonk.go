package marketing

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// A store's Listmonk server, from store.config.listmonk. Its password never leaves this process except to that server.
type listServer struct {
	url, user string
	token     secrets.Secret
	list      any
}

// serverOf returns nil when the store has none.
func (s *Service) serverOf(ctx context.Context, tx *tenancy.Tx, config any) (*listServer, error) {
	l := &listServer{url: adminreq.TextAt(config, "listmonk", "url"), user: adminreq.TextAt(config, "listmonk", "apiUser"), token: secrets.Secret(adminreq.TextAt(config, "listmonk", "apiToken")),
		list: adminreq.At(config, "listmonk", "listId")}
	token, err := storekeys.Open(ctx, tx, s.Key, storekeys.Listmonk, l.token.Reveal())
	if l.token = secrets.Secret(token); err != nil || l.url == "" || token == "" {
		return nil, err
	}
	return l, nil
}

func listID(v any) (int64, bool) {
	n, ok := v.(float64)
	if !ok {
		return 0, false
	}
	id, ok := jsnum.SafeInteger(n)
	return id, ok && id > 0
}

func (s *Service) serverFor(ctx context.Context, storeID string) (l *listServer, err error) {
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, "select coalesce(config, '{}') from store where id = $1", tx.StoreID()).Scan(&raw); err != nil {
			return err
		}
		config, err := reqin.Decode(raw)
		if err != nil {
			return err
		}
		l, err = s.serverOf(ctx, tx, config)
		return err
	})
	return l, err
}

const listCall = 10 * time.Second

// send sends one request and returns a successful answer. Its errors are for the admin: they name the path and the status, never
// what the server wrote.
func (s *Service) send(ctx context.Context, l *listServer, method, path string, body any) ([]byte, error) {
	r := outbound.Request{Method: method, URL: strings.TrimSuffix(l.url, "/") + path,
		Header: http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(l.user+":"+l.token.Reveal()))}, "Content-Type": {"application/json"}}}
	if body != nil {
		var err error
		if r.Body, err = jsonx.Marshal(body); err != nil {
			return nil, err
		}
	}
	var res *outbound.Response
	if err := outbound.WithDeadline(ctx, listCall, func(ctx context.Context) (err error) { res, err = s.Outbound.Do(ctx, r); return err }); err != nil {
		if errors.Is(err, outbound.ErrInTheClear) {
			return nil, coded(http.StatusBadRequest, "VALIDATION_ERROR", "url", "The Listmonk address must start with https://, or its password would travel unencrypted")
		}
		s.Log.Warn("listmonk request failed", "path", path, "err", err)
		return nil, refuse(http.StatusConflict, "listmonk could not be reached")
	}
	if res.Status < 200 || res.Status > 299 {
		return nil, coded(http.StatusConflict, "LISTMONK_REFUSED", "", fmt.Sprintf("listmonk %s %d: refused", path, res.Status))
	}
	return res.Body, nil
}

// ask is send for an answer that must be an object, or empty.
func (s *Service) ask(ctx context.Context, l *listServer, method, path string, body any) (any, error) {
	raw, err := s.send(ctx, l, method, path, body)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return obj{}, nil
	}
	answer, err := reqin.Decode(raw)
	if _, ok := answer.(*reqin.Object); err != nil || !ok {
		return nil, coded(http.StatusConflict, "LISTMONK_BAD_ANSWER", "", "listmonk "+path+" gave no usable answer")
	}
	return answer, nil
}

// ListServer is GET /v1/admin/marketing/config.
func (s *Service) ListServer() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		l, err := s.serverFor(c.Context(), c.Store.StoreID)
		if err != nil {
			return err
		}
		var address, list any
		if l != nil {
			address = l.url
			if id, ok := listID(l.list); ok {
				list = id
			}
		}
		return c.OK(obj{kv("configured", l != nil), kv("url", address), kv("listId", list)})
	})
}

func managing(body reqin.Type) adminreq.Input {
	return adminreq.Input{Body: body, May: []adminreq.May{adminreq.Manage}}
}

// SetListServer is PATCH /v1/admin/marketing/config. The connection and the list are tried before they are saved, and a change
// that somebody else saved in the meantime wins.
func (s *Service) SetListServer() adminreq.Handler {
	body := reqin.Shape(field("url", reqin.String(reqin.URL())), field("apiUser", adminreq.Text(1, 255)), field("apiToken", adminreq.Text(1, 1024)), field("listId", reqin.Optional(reqin.Int(reqin.Positive()))))
	return s.desk.Route(managing(body), func(c *call) error {
		stored := func(ctx context.Context, tx *tenancy.Tx, sql string) (config obj, token string, err error) {
			var raw []byte
			if err := tx.QueryRow(ctx, sql, tx.StoreID()).Scan(&raw); err != nil {
				return nil, "", err
			}
			v, err := reqin.Decode(raw)
			if err != nil {
				return nil, "", err
			}
			config = adminreq.Object(v)
			token, err = storekeys.Open(ctx, tx, s.Key, storekeys.Listmonk, adminreq.TextAt(config, "listmonk", "apiToken"))
			return config, token, err
		}
		var before obj
		var tokenBefore string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			before, tokenBefore, err = stored(ctx, tx, "select coalesce(config, '{}') from store where id = $1")
			return err
		}); err != nil {
			return err
		}
		l := &listServer{user: c.Body.Text("apiUser"), token: secrets.Secret(c.Body.Text("apiToken"))}
		err := outbound.WithDeadline(c.Context(), listCall, func(ctx context.Context) (err error) {
			l.url, err = adminreq.SafeURL(ctx, s.Outbound, c.Body.Text("url"))
			return err
		})
		var typed *httpx.Error
		if errors.As(err, &typed) {
			return err
		}
		if err != nil {
			s.Log.Warn("listmonk address check failed", "err", err)
			return refuse(http.StatusConflict, "listmonk could not be reached")
		}
		id, ok := c.Body.Int("listId"), true
		if !c.Body.Has("listId") {
			id, ok = listID(adminreq.At(before, "listmonk", "listId"))
		}
		if !ok {
			return refuse(http.StatusConflict, "Configure a positive Listmonk list ID")
		}
		lists, err := s.ask(c.Context(), l, http.MethodGet, "/api/lists", nil)
		if err != nil {
			return err
		}
		target, err := s.ask(c.Context(), l, http.MethodGet, "/api/lists/"+strconv.FormatInt(id, 10), nil)
		if err != nil {
			return err
		}
		if got, ok := listID(adminreq.At(target, "data", "id")); !ok || got != id {
			return refuse(http.StatusConflict, "Listmonk list ID was not found")
		}
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			now, token, err := stored(ctx, tx, "select coalesce(config, '{}') from store where id = $1 for update")
			if err != nil {
				return err
			}
			if token != tokenBefore {
				return refuse(http.StatusConflict, "Listmonk configuration changed; retry")
			}
			for _, key := range []string{"url", "apiUser", "listId"} {
				if adminreq.At(now, "listmonk", key) != adminreq.At(before, "listmonk", key) {
					return refuse(http.StatusConflict, "Listmonk configuration changed; retry")
				}
			}
			text, err := adminreq.Encoded(adminreq.Set(now, "listmonk", obj{kv("url", l.url), kv("apiUser", l.user), kv("listId", id)}))
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "update store set config = $2::text::jsonb where id = $1", tx.StoreID(), text); err != nil {
				return err
			}
			if err := storekeys.Save(ctx, tx, s.Key, storekeys.Listmonk, l.token.Reveal(), c.Admin.Email); err != nil {
				return err
			}
			// The audit log never holds the login, only whether it changed.
			changed := adminreq.At(now, "listmonk", "apiUser") != l.user || token != l.token.Reveal()
			return c.Audit(ctx, tx, "store", tx.StoreID(), "settings_update", obj{kv("section", "listmonk"),
				kv("before", obj{kv("url", adminreq.At(now, "listmonk", "url")), kv("listId", adminreq.At(now, "listmonk", "listId"))}), kv("after", obj{kv("url", l.url), kv("listId", id)}), kv("loginChanged", changed)})
		}); err != nil {
			return err
		}
		s.configs.Announce(c.Context(), c.Store.Slug)
		total := adminreq.At(lists, "data", "total")
		if total == nil {
			total = 0
		}
		return c.OK(obj{kv("ok", true), kv("lists", total)})
	})
}

var errNoServer = refuse(http.StatusConflict, "Listmonk not configured")

func (s *Service) configured(c *call) (*listServer, error) {
	l, err := s.serverFor(c.Context(), c.Store.StoreID)
	if err == nil && l == nil {
		err = errNoServer
	}
	return l, err
}

// Lists is GET /v1/admin/marketing/lists.
func (s *Service) Lists() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		l, err := s.configured(c)
		if err != nil {
			return err
		}
		answer, err := s.ask(c.Context(), l, http.MethodGet, "/api/lists?per_page=100", nil)
		if err != nil {
			return err
		}
		results, _ := adminreq.At(answer, "data", "results").([]any)
		lists := make([]obj, len(results))
		for i, r := range results {
			lists[i] = obj{}
			for _, name := range [][2]string{{"id", "id"}, {"name", "name"}, {"subscriber_count", "subscribers"}, {"type", "type"}} {
				if o, ok := r.(*reqin.Object); ok && o.Has(name[0]) {
					lists[i].Add(name[1], o.Value(name[0]))
				}
			}
		}
		return c.OK(obj{kv("lists", lists)})
	})
}

const (
	syncLimit = 5000
	syncTime  = time.Minute
)

// SyncCustomers is POST /v1/admin/marketing/sync: every customer with a verified address joins the list. What was refused or not
// reached in time is counted, not hidden.
func (s *Service) SyncCustomers() adminreq.Handler {
	type person struct {
		email       string
		first, last *string
	}
	return s.desk.Route(managing(reqin.Shape(field("listId", reqin.Int()))), func(c *call) error {
		list := c.Body.Int("listId")
		l, err := s.configured(c)
		if err != nil {
			return err
		}
		var people []person
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			people, err = adminreq.Scan(ctx, tx, func(p *person) []any { return []any{&p.email, &p.first, &p.last} },
				"select email, first_name, last_name from customer where email_verified = true order by id limit $1", syncLimit)
			return err
		}); err != nil {
			return err
		}
		synced, failed := 0, 0
		ctx, cancel := context.WithTimeout(c.Context(), syncTime)
		defer cancel()
		for _, p := range people {
			if ctx.Err() != nil {
				failed++
				continue
			}
			var names []string
			for _, n := range []*string{p.first, p.last} {
				if n != nil && *n != "" {
					names = append(names, *n)
				}
			}
			name := strings.Join(names, " ")
			if name == "" {
				name = p.email
			}
			if _, err := s.ask(ctx, l, http.MethodPost, "/api/subscribers", obj{kv("email", p.email), kv("name", name), kv("lists", []int64{list}), kv("status", "enabled"), kv("preconfirm_subscriptions", true)}); err != nil {
				failed++
			} else {
				synced++
			}
		}
		if failed > 0 {
			s.Log.Error("listmonk sync partial failure", "failed", failed, "total", len(people))
		}
		if err := s.DB.WithStore(context.WithoutCancel(c.Context()), c.Store.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			return c.Audit(ctx, tx, "marketing", strconv.FormatInt(list, 10), "listmonk_sync", obj{kv("synced", synced), kv("failed", failed)})
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("synced", synced), kv("failed", failed)})
	})
}

// CreateCampaign is POST /v1/admin/marketing/campaigns. It makes a draft; sending stays in Listmonk.
func (s *Service) CreateCampaign() adminreq.Handler {
	body := reqin.Shape(field("name", adminreq.Text(1, 255)), field("subject", adminreq.Text(1, 998)), field("listId", reqin.Int()), field("body", reqin.Default(reqin.String(reqin.Max(500_000)), "")))
	return s.desk.Route(managing(body), func(c *call) error {
		l, err := s.configured(c)
		if err != nil {
			return err
		}
		html := c.Body.Text("body")
		if html == "" {
			html = "<p></p>"
		}
		answer, err := s.ask(c.Context(), l, http.MethodPost, "/api/campaigns", obj{kv("name", c.Body.Text("name")), kv("subject", c.Body.Text("subject")), kv("lists", []int64{c.Body.Int("listId")}),
			kv("type", "regular"), kv("content_type", "html"), kv("body", html)})
		if err != nil {
			return err
		}
		return c.OK(obj{kv("id", adminreq.At(answer, "data", "id")), kv("name", c.Body.Text("name"))})
	})
}

var errNoLink = coded(http.StatusNotFound, "NOT_FOUND", "", "link not valid")

// LegacyNewsletter is POST /v1/shop/newsletter/legacy/{action}/{uuid}, for the links in mail that the previous platform sent.
// The uuid is Listmonk's own, one for each subscriber, and only the store's own list is touched.
func (s *Service) LegacyNewsletter(w http.ResponseWriter, r *http.Request) error {
	action, err := reqin.Param(r, "action", reqin.Enum("confirm", "unsubscribe"))
	if err != nil {
		return reqin.Answer(w, err)
	}
	id, err := reqin.Param(r, "uuid", reqin.String(reqin.UUID()))
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	key, err := jsonx.Marshal([]string{st.ID, ratelimit.IPKey(s.ClientIP(r))})
	if err != nil {
		return err
	}
	retry, err := s.Limiter.Backend().Consume(r.Context(), "listmonk-legacy-link", string(key), time.Minute, 20)
	if err != nil {
		return err
	}
	if retry > 0 {
		return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many attempts — try again in " + strconv.Itoa(retry) + "s", RetryAfter: time.Duration(retry) * time.Second}
	}
	l, err := s.serverFor(r.Context(), st.ID)
	if err != nil {
		return err
	}
	if l == nil {
		return errNoLink
	}
	result, email, err := s.applyLink(r.Context(), l, action, id)
	if errors.Is(err, errNoLink) {
		return err
	}
	if err != nil {
		s.Log.Error("newsletter link failed", "action", action, "err", err)
		return coded(http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "", "newsletter system unavailable")
	}
	return httpx.WriteJSON(w, http.StatusOK, obj{kv("result", result), kv("email", email)})
}

// applyLink does what the link says, once. An address that opted out is never brought back by an old confirmation: that takes a
// new sign-up.
func (s *Service) applyLink(ctx context.Context, l *listServer, action, id string) (result, email string, err error) {
	list, ok := listID(l.list)
	if !ok {
		return "", "", errNoLink
	}
	raw, err := s.send(ctx, l, http.MethodGet, "/api/subscribers?query="+jsval.EncodeComponent("subscribers.uuid = '"+id+"'")+"&per_page=1", nil)
	if err != nil {
		return "", "", err
	}
	answer, err := reqin.Decode(raw)
	if err != nil || answer == nil {
		return "", "", errors.New("listmonk gave no usable answer")
	}
	results, _ := adminreq.At(answer, "data", "results").([]any)
	if len(results) == 0 {
		return "", "", errNoLink
	}
	who := adminreq.Object(results[0])
	number, whole := adminreq.Value(who, "id").(float64)
	lists, listed := adminreq.Value(who, "lists").([]any)
	if _, safe := jsnum.SafeInteger(number); !whole || !safe || !listed || !strings.EqualFold(adminreq.TextAt(who, "uuid"), id) {
		return "", "", errNoLink
	}
	if status := adminreq.TextAt(who, "status"); status == "blocklisted" || status == "disabled" {
		return "", "", errNoLink
	}
	email = adminreq.TextAt(who, "email")
	state := ""
	for _, x := range lists {
		if n, ok := adminreq.At(x, "id").(float64); ok && n == float64(list) {
			state = adminreq.TextAt(x, "subscription_status")
			break
		}
	}
	change := obj{kv("ids", []float64{number}), kv("target_list_ids", []int64{list})}
	switch {
	case action == "confirm" && state == "confirmed":
		return "already_confirmed", email, nil
	case state == "unsubscribed", action == "unsubscribe" && state == "":
		return "already_unsubscribed", email, nil
	case action == "confirm":
		result, change = "confirmed", append(change, kv("action", "add"), kv("status", "confirmed"))
	default:
		result, change = "unsubscribed", append(change, kv("action", "unsubscribe"))
	}
	_, err = s.send(ctx, l, http.MethodPut, "/api/subscribers/lists", change)
	return result, email, err
}
