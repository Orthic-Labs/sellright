package marketing

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The times of these lists are the database's own text, as clients have always read them.

const matching = " from subscriber where ($1::text is null or kind = $1) and ($2::text is null or topic = $2) and ($3::text is null or status = $3)"

func subscriberFilter(more ...reqin.Field) reqin.Type {
	return reqin.Shape(append([]reqin.Field{field("kind", reqin.Optional(reqin.Enum("newsletter", "waitlist"))), field("topic", reqin.Optional(reqin.String())),
		field("status", reqin.Optional(reqin.Enum("pending", "confirmed", "unsubscribed", "bounced")))}, more...)...)
}

// Subscribers is GET /v1/admin/subscribers.
func (s *Service) Subscribers() adminreq.Handler {
	type row struct {
		ID        string  `json:"id"`
		Email     string  `json:"email"`
		Name      *string `json:"name"`
		Kind      string  `json:"kind"`
		Topic     string  `json:"topic"`
		Status    string  `json:"status"`
		Source    *string `json:"source"`
		Synced    *string `json:"listmonkSyncedAt"`
		Confirmed *string `json:"confirmedAt"`
		Created   string  `json:"createdAt"`
	}
	size := reqin.Default(reqin.Coerced(reqin.Int(reqin.Positive(), reqin.AtMost(500))), int64(50))
	query := subscriberFilter(field("page", reqin.Default(reqin.Coerced(reqin.Int(reqin.Positive())), int64(1))), field("pageSize", size))
	return s.desk.Route(adminreq.Input{Query: query}, func(c *call) error {
		q := c.Query
		page, size := q.Int("page"), q.Int("pageSize")
		var items []row
		var total int64
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if items, err = adminreq.Scan(ctx, tx, func(r *row) []any {
				return []any{&r.ID, &r.Email, &r.Name, &r.Kind, &r.Topic, &r.Status, &r.Source, &r.Synced, &r.Confirmed, &r.Created}
			}, "select id::text, email, name, kind, topic, status, source, listmonk_synced_at::text, confirmed_at::text, created_at::text"+matching+" order by created_at desc, id desc limit $4 offset $5",
				q.Ptr("kind"), q.Ptr("topic"), q.Ptr("status"), size, (page-1)*size); err != nil {
				return err
			}
			return tx.QueryRow(ctx, "select count(*)"+matching, q.Ptr("kind"), q.Ptr("topic"), q.Ptr("status")).Scan(&total)
		}); err != nil {
			return err
		}
		return c.OK(obj{kv("items", items), kv("total", total), kv("page", page), kv("pageSize", size)})
	})
}

// ExportSubscribers is GET /v1/admin/subscribers/export. It reads many people's addresses at once, so it is recorded.
func (s *Service) ExportSubscribers() adminreq.Handler {
	return s.desk.Route(adminreq.Input{Query: subscriberFilter()}, func(c *call) error {
		q := c.Query
		var rows [][9]*string
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if rows, err = adminreq.Scan(ctx, tx, func(r *[9]*string) []any {
				into := make([]any, len(r))
				for i := range r {
					into[i] = &r[i]
				}
				return into
			}, "select email, name, kind, topic, status, source, confirmed_at::text, unsubscribed_at::text, created_at::text"+matching+" order by created_at desc, id desc",
				q.Ptr("kind"), q.Ptr("topic"), q.Ptr("status")); err != nil {
				return err
			}
			return c.Audit(ctx, tx, "subscriber", "", "export", obj{kv("kind", q.Ptr("kind")), kv("topic", q.Ptr("topic")), kv("status", q.Ptr("status")), kv("rows", len(rows))})
		}); err != nil {
			return err
		}
		lines := make([]string, len(rows))
		for i, r := range rows {
			cells := make([]string, len(r))
			for j, v := range r {
				if v != nil {
					cells[j] = adminreq.CSVCell(*v)
				}
			}
			lines[i] = strings.Join(cells, ",")
		}
		return csv(c.W, "subscribers-"+c.Store.Slug+".csv", "email,name,kind,topic,status,source,confirmed_at,unsubscribed_at,created_at\n"+strings.Join(lines, "\n")+"\n")
	})
}

// SubscriberStats is GET /v1/admin/subscribers/stats.
func (s *Service) SubscriberStats() adminreq.Handler {
	return s.desk.Route(adminreq.Input{}, func(c *call) error {
		var counts json.RawMessage
		if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, `select coalesce(json_agg(json_build_object('kind', kind, 'topic', topic, 'status', status, 'n', n) order by kind, topic, status), '[]')
				from (select kind, topic, status, count(*)::int as n from subscriber group by kind, topic, status) c`).Scan(&counts)
		}); err != nil {
			return err
		}
		v, err := reqin.Decode(counts)
		if err != nil {
			return err
		}
		return c.OK(obj{kv("counts", v)})
	})
}
