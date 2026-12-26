package delivery

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Subscribers tells each store's Listmonk server about confirmed newsletter sign-ups and paid orders. Back-in-stock
// requests stay out: people gave those addresses for one mail. An address that opted out at the server stays out.
//
// There is no claim. The lease keeps two passes apart, and each step can be repeated without harm.
type Subscribers struct {
	DB    *tenancy.DB
	Send  Sender
	Log   *slog.Logger
	Key   secrets.Key // opens the store's key
	Limit int         // per store and pass; 0 is 200

	// failed rows wait here, in memory: a restart only means one early try. The pass runs one at a time.
	failed map[string]failedRow
}

type failedRow struct {
	times int
	next  time.Time
}

const (
	syncWindow  = time.Minute
	syncCall    = 10 * time.Second
	syncBatch   = 200
	syncTracked = 10_000
)

func syncWait(times int) time.Duration {
	return min(5*time.Minute<<max(0, min(times, 20)-1), 6*time.Hour)
}

type listServer struct {
	URL, APIUser, APIToken string
	ListID                 float64
}

type subscriber struct {
	id, email string
	name      *string
}

type remote struct {
	ID     float64
	Email  string
	Status string
	Lists  *[]struct {
		ID     float64
		Status string `json:"subscription_status"`
	}
}

// Pass syncs what is waiting. The stores that are left share the time that is left, so that one slow server cannot use it
// all. suppressed counts addresses the server keeps out.
func (s *Subscribers) Pass(ctx context.Context) (synced, suppressed, failures int, err error) {
	if s.failed == nil {
		s.failed = map[string]failedRow{}
	}
	end := time.Now().Add(syncWindow)
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	type store struct {
		id, slug string
		config   *string
	}
	var stores []store
	if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		stores, err = collect(ctx, tx, func(scan func(...any) error) (r store, err error) { return r, scan(&r.id, &r.slug, &r.config) }, "SELECT id::text, slug, config->>'listmonk' FROM store ORDER BY id")
		return err
	}); err != nil {
		return 0, 0, 0, err
	}
	for i, st := range stores {
		if ctx.Err() != nil {
			break
		}
		var c listServer
		if st.config == nil || json.Unmarshal([]byte(*st.config), &c) != nil || c.URL == "" {
			continue // the rows wait until it is set up
		}
		var err error
		if c.APIToken, err = (storekeys.Reader{DB: s.DB, Key: s.Key}).Open(ctx, st.id, storekeys.Listmonk, c.APIToken); err != nil {
			s.Log.Error("listmonk-sync skipped: the key could not be read", "store", st.slug, "err", err)
			failures++
			continue
		}
		if c.APIToken == "" {
			continue
		}
		if c.ListID <= 0 || c.ListID != math.Trunc(c.ListID) || c.ListID > jsnum.MaxSafeInteger {
			s.Log.Info("listmonk-sync skipped: configure a positive listId; subscriber rows remain queued", "store", st.slug)
			continue
		}
		waiting := []string{} // not nil: "different from all of NULL" is never true
		for id, f := range s.failed {
			if time.Now().Before(f.next) {
				waiting = append(waiting, id)
			}
		}
		var due []subscriber
		if err := s.DB.WithStore(ctx, st.id, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			due, err = collect(ctx, tx, func(scan func(...any) error) (r subscriber, err error) { return r, scan(&r.id, &r.email, &r.name) },
				`SELECT id::text, email, name FROM subscriber WHERE store_id = $1 AND status = 'confirmed' AND listmonk_synced_at IS NULL AND kind IN ('newsletter', 'order')
				AND id <> ALL($2::text[]::uuid[]) ORDER BY created_at, id LIMIT $3 FOR UPDATE SKIP LOCKED`, st.id, waiting, cmpOr(s.Limit, syncBatch))
			return err
		}); err != nil {
			return synced, suppressed, failures, err
		}
		share, stop := context.WithTimeout(ctx, time.Until(end)/time.Duration(len(stores)-i))
		var done []string
		kept := 0
		for _, r := range due {
			if share.Err() != nil {
				break
			}
			ok, err := s.sync(share, c, r)
			if err != nil {
				failures++
				if share.Err() == nil { // running out of time is not this row's fault
					s.note(r.id)
				}
				s.Log.Info("listmonk-sync failed", "store", st.slug, "subscriber", r.id, "err", failureText(err))
				continue
			}
			if !ok {
				kept++
			}
			done = append(done, r.id)
			delete(s.failed, r.id)
		}
		stop()
		if len(done) > 0 {
			if err := s.DB.WithStore(context.WithoutCancel(ctx), st.id, func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := tx.Exec(ctx, "UPDATE subscriber SET listmonk_synced_at = now(), updated_at = now() WHERE store_id = $1 AND status = 'confirmed' AND listmonk_synced_at IS NULL AND id = ANY($2::text[]::uuid[])", st.id, done)
				return err
			}); err != nil {
				return synced, suppressed, failures, err
			}
			synced, suppressed = synced+len(done)-kept, suppressed+kept
		}
	}
	return synced, suppressed, failures, nil
}

func (s *Subscribers) note(id string) {
	f := s.failed[id]
	if f.times == 0 && len(s.failed) >= syncTracked {
		for k := range s.failed { // forgetting one only means an early try
			delete(s.failed, k)
			break
		}
	}
	f.times++
	f.next = time.Now().Add(syncWait(f.times))
	s.failed[id] = f
}

// sync puts one address on the list. It reports false when the server keeps the address out.
func (s *Subscribers) sync(ctx context.Context, c listServer, r subscriber) (bool, error) {
	list := int64(c.ListID)
	call := func(method, path string, body any, out any) (int, error) {
		req := outbound.Request{Method: method, URL: strings.TrimSuffix(c.URL, "/") + path, Header: http.Header{
			"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(c.APIUser+":"+c.APIToken))}, "Content-Type": {"application/json"}}}
		if body != nil {
			b, err := jsonx.Marshal(body)
			if err != nil {
				return 0, err
			}
			req.Body = b
		}
		var res *outbound.Response
		err := outbound.WithDeadline(ctx, syncCall, func(ctx context.Context) (err error) {
			res, err = s.Send.Do(ctx, req)
			return err
		})
		if err != nil {
			return 0, err
		}
		if out != nil && res.Status >= 200 && res.Status < 300 && json.Unmarshal(res.Body, out) != nil {
			return 0, errors.New("the list server sent something else than JSON")
		}
		return res.Status, nil
	}
	ok := func(status int) bool { return status >= 200 && status < 300 }
	name := r.email
	if str(r.name) != "" {
		name = *r.name
	}
	var one struct{ Data *remote }
	// The address is confirmed here already; the server must not ask again.
	status, err := call(http.MethodPost, "/api/subscribers", struct {
		Email   string  `json:"email"`
		Name    string  `json:"name"`
		Status  string  `json:"status"`
		Lists   []int64 `json:"lists"`
		Confirm bool    `json:"preconfirm_subscriptions"`
	}{r.email, name, "enabled", []int64{list}, true}, &one)
	if err != nil {
		return false, err
	}
	if ok(status) {
		on, member, err := one.Data.member(r.email, list)
		if err == nil && !member {
			err = errors.New("provider created subscriber without configured list membership")
		}
		return on, err
	}
	if status != http.StatusConflict {
		return false, fmt.Errorf("HTTP %d", status)
	}
	// The address is known there. That says nothing about this list, and the answer to the search is checked before anything
	// is written.
	literal := strings.ReplaceAll(strings.ReplaceAll(r.email, `\`, `\\`), "'", "''")
	var many struct {
		Data struct{ Results []*remote }
	}
	if status, err = call(http.MethodGet, "/api/subscribers?query="+escapeComponent("subscribers.email = E'"+literal+"'")+"&per_page=1", nil, &many); err != nil {
		return false, err
	}
	if !ok(status) {
		return false, fmt.Errorf("subscriber lookup HTTP %d", status)
	}
	var there *remote
	if len(many.Data.Results) > 0 {
		there = many.Data.Results[0]
	}
	on, member, err := there.member(r.email, list)
	if err != nil || member {
		return on, err
	}
	id := strconv.FormatInt(int64(there.ID), 10)
	// This call adds a membership only where there is none. The plain one would overwrite an opt-out made in the meantime.
	if status, err = call(http.MethodPut, "/api/subscribers/query/lists", struct {
		Query  string  `json:"query"`
		Action string  `json:"action"`
		Lists  []int64 `json:"target_list_ids"`
		Status string  `json:"status"`
	}{"subscribers.id = " + id + " AND subscribers.status = 'enabled'", "add", []int64{list}, "confirmed"}, nil); err != nil {
		return false, err
	}
	if !ok(status) {
		return false, fmt.Errorf("list enrollment HTTP %d", status)
	}
	one.Data = nil
	if status, err = call(http.MethodGet, "/api/subscribers/"+url.PathEscape(id), nil, &one); err != nil {
		return false, err
	}
	if !ok(status) {
		return false, fmt.Errorf("membership readback HTTP %d", status)
	}
	if one.Data == nil || one.Data.ID != there.ID {
		return false, errors.New("membership readback returned another subscriber")
	}
	on, member, err = one.Data.member(r.email, list)
	if err == nil && !member {
		err = errors.New("provider did not enroll subscriber into the configured list")
	}
	return on, err
}

// member reads the address's standing: on the list, kept off it, or (member false) neither.
func (r *remote) member(email string, list int64) (on, member bool, err error) {
	same := func(a, b string) bool { return jsnum.Lower(jsnum.Trim(a)) == jsnum.Lower(jsnum.Trim(b)) }
	if r == nil || r.ID <= 0 || r.ID != math.Trunc(r.ID) || r.ID > jsnum.MaxSafeInteger || !same(r.Email, email) || r.Lists == nil {
		return false, false, errors.New("duplicate subscriber lookup did not return the requested address & memberships")
	}
	switch r.Status {
	case "blocklisted", "disabled":
		return false, true, nil
	case "enabled":
	default:
		return false, false, errors.New("unknown provider subscriber status")
	}
	for _, l := range *r.Lists {
		if l.ID != float64(list) {
			continue
		}
		switch l.Status {
		case "confirmed":
			return true, true, nil
		case "unsubscribed", "unconfirmed":
			return false, true, nil
		}
		return false, false, errors.New("unknown provider membership status")
	}
	return false, false, nil
}
