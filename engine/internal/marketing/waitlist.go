package marketing

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// waitlistCap bounds the report. It holds counts only and no address.
const waitlistCap = 5000

type demand struct {
	Key           string  `json:"key"` // the variant, or the product when grouped
	ProductName   string  `json:"productName"`
	ProductSlug   *string `json:"productSlug"`
	VariantName   *string `json:"variantName"`
	SKU           *string `json:"sku"`
	Available     *int64  `json:"available"` // nil: no stock row, or the variant is gone
	Variants      int64   `json:"variants"`
	Pending       int64   `json:"pending"`
	Notified      int64   `json:"notified"`
	Canceled      int64   `json:"canceled"`
	Unconfirmed   int64   `json:"unconfirmed"`
	LegacyClosed  int64   `json:"legacyClosed"`
	Total         int64   `json:"total"`
	LastSignup    *string `json:"lastSignupAt"`
	OldestPending *string `json:"oldestPendingAt"`

	product      string
	last, oldest *time.Time
}

type waitlist struct {
	GroupBy string `json:"groupBy"`
	Range   struct {
		From *string `json:"from"`
		To   *string `json:"to"`
	} `json:"range"`
	Summary struct {
		Pending      int64 `json:"pending"`
		Notified     int64 `json:"notified"`
		Canceled     int64 `json:"canceled"`
		Unconfirmed  int64 `json:"unconfirmed"`
		LegacyClosed int64 `json:"legacyClosed"`
		Total        int64 `json:"total"`
		Variants     int64 `json:"variants"`
		Products     int64 `json:"products"`
	} `json:"summary"`
	Rows      []demand `json:"rows"`
	Truncated bool     `json:"truncated"`
}

func waitlistQuery() adminreq.Input {
	return adminreq.Input{Query: reqin.Shape(field("from", reqin.Optional(reqin.String())), field("to", reqin.Optional(reqin.String())), field("groupBy", reqin.Default(reqin.Enum("variant", "product"), "variant")),
		field("sort", reqin.Default(reqin.Enum("pending", "total", "notified", "canceled", "product", "variant", "available", "lastSignup", "oldestPending"), "pending")),
		field("dir", reqin.Default(reqin.Enum("asc", "desc"), "desc")))}
}

// days returns the first moment of the range and the first after it. Both named days are in it, in UTC.
func days(q *reqin.Object) (from, until *time.Time, err error) {
	read := func(name string) (*time.Time, error) {
		if !q.Has(name) {
			return nil, nil
		}
		t, err := time.Parse(time.DateOnly, q.Text(name))
		if err != nil {
			return nil, refuse(http.StatusBadRequest, name+" must be a real date (YYYY-MM-DD)")
		}
		return &t, nil
	}
	if from, err = read("from"); err != nil {
		return nil, nil, err
	}
	if until, err = read("to"); err != nil {
		return nil, nil, err
	}
	if from != nil && until != nil && from.After(*until) {
		return nil, nil, refuse(http.StatusBadRequest, "from must not be after to")
	}
	if until != nil {
		next := until.AddDate(0, 0, 1)
		until = &next
	}
	return from, until, nil
}

// Two kinds of sign-up feed the same notice: restock_request, and the imported subscriber rows whose topic names the variant. A
// notified imported row looks like one whose owner opted out, so both are "legacy closed".
const demandSQL = `with lane as (
		select r.variant_id, r.status as bucket, r.created_at, r.product_name, r.variant_name, r.product_slug from restock_request r
			where r.store_id = $1 and ($2::timestamptz is null or r.created_at >= $2) and ($3::timestamptz is null or r.created_at < $3)
		union all
		select case when u.topic ~ '^restock:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' then substr(u.topic, 9)::uuid end,
			case u.status when 'confirmed' then 'pending' when 'pending' then 'unconfirmed' else 'legacy_closed' end, u.created_at, null, null, null from subscriber u
			where u.store_id = $1 and u.kind = 'waitlist' and u.topic like 'restock:%' and ($2::timestamptz is null or u.created_at >= $2) and ($3::timestamptz is null or u.created_at < $3))
	select l.variant_id::text, coalesce(v.product_id::text, max(l.product_slug), l.variant_id::text), coalesce(max(p.name), max(l.product_name), 'Unknown product'), coalesce(max(p.slug), max(l.product_slug)),
		coalesce(max(v.name), max(l.variant_name), 'Unknown variant'), max(v.sku), max(k.on_hand) + max(k.incoming) - max(k.allocated),
		count(*) filter (where l.bucket = 'pending'), count(*) filter (where l.bucket = 'notified'), count(*) filter (where l.bucket = 'canceled'), count(*) filter (where l.bucket = 'unconfirmed'),
		count(*) filter (where l.bucket = 'legacy_closed'), count(*), max(l.created_at), min(l.created_at) filter (where l.bucket = 'pending')
	from lane l left join product_variant v on v.id = l.variant_id and v.store_id = $1 left join product p on p.id = v.product_id and p.store_id = $1 left join stock k on k.variant_id = v.id and k.store_id = $1
	where l.variant_id is not null group by l.variant_id, v.product_id
	order by count(*) filter (where l.bucket = 'pending') desc, count(*) desc, l.variant_id limit $4`

func (s *Service) report(c *call) (out waitlist, err error) {
	q := c.Query
	from, until, err := days(q)
	if err != nil {
		return out, err
	}
	var rows []demand
	if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) (err error) {
		rows, err = adminreq.Scan(ctx, tx, func(d *demand) []any {
			return []any{&d.Key, &d.product, &d.ProductName, &d.ProductSlug, &d.VariantName, &d.SKU, &d.Available, &d.Pending, &d.Notified, &d.Canceled, &d.Unconfirmed, &d.LegacyClosed, &d.Total, &d.last, &d.oldest}
		}, demandSQL, tx.StoreID(), from, until, waitlistCap+1)
		return err
	}); err != nil {
		return out, err
	}
	out.GroupBy, out.Truncated = q.Text("groupBy"), len(rows) > waitlistCap
	out.Range.From, out.Range.To = q.Ptr("from"), q.Ptr("to")
	rows = rows[:min(len(rows), waitlistCap)]
	products := map[string]bool{}
	for i := range rows {
		r := &rows[i]
		r.Variants, r.LastSignup, r.OldestPending = 1, jsval.ISOOrNil(r.last), jsval.ISOOrNil(r.oldest)
		products[r.product] = true
		t := &out.Summary
		t.Pending, t.Notified, t.Canceled = t.Pending+r.Pending, t.Notified+r.Notified, t.Canceled+r.Canceled
		t.Unconfirmed, t.LegacyClosed, t.Total = t.Unconfirmed+r.Unconfirmed, t.LegacyClosed+r.LegacyClosed, t.Total+r.Total
	}
	out.Summary.Variants, out.Summary.Products = int64(len(rows)), int64(len(products))
	if out.GroupBy == "product" {
		rows = byProduct(rows)
	}
	sortDemand(rows, q.Text("sort"), q.Text("dir"))
	out.Rows = rows
	return out, nil
}

func byProduct(rows []demand) []demand {
	out, at := []demand{}, map[string]int{}
	for _, r := range rows {
		i, ok := at[r.product]
		if !ok {
			at[r.product] = len(out)
			r.Key, r.VariantName, r.SKU = r.product, nil, nil
			out = append(out, r)
			continue
		}
		sum := &out[i]
		if r.Available != nil {
			units := *r.Available
			if sum.Available != nil {
				units += *sum.Available
			}
			sum.Available = &units
		}
		sum.Variants, sum.Pending, sum.Notified = sum.Variants+1, sum.Pending+r.Pending, sum.Notified+r.Notified
		sum.Canceled, sum.Unconfirmed, sum.LegacyClosed, sum.Total = sum.Canceled+r.Canceled, sum.Unconfirmed+r.Unconfirmed, sum.LegacyClosed+r.LegacyClosed, sum.Total+r.Total
		if r.LastSignup != nil && (sum.LastSignup == nil || *r.LastSignup > *sum.LastSignup) {
			sum.LastSignup = r.LastSignup
		}
		if r.OldestPending != nil && (sum.OldestPending == nil || *r.OldestPending < *sum.OldestPending) {
			sum.OldestPending = r.OldestPending
		}
	}
	return out
}

// sortDemand sorts by the asked column; what has no value comes last in both directions.
func sortDemand(rows []demand, by, direction string) {
	loose, exact := collate.New(language.English, collate.Loose), collate.New(language.English) // not safe for concurrent use, so one per call
	sign := -1
	if direction == "asc" {
		sign = 1
	}
	text := func(a, b *string) int {
		switch {
		case a == nil && b == nil:
			return 0
		case a == nil:
			return 1
		case b == nil:
			return -1
		}
		return sign * loose.CompareString(*a, *b)
	}
	first := func(a, b *demand) int {
		switch by {
		case "pending":
			return sign * cmp.Compare(a.Pending, b.Pending)
		case "total":
			return sign * cmp.Compare(a.Total, b.Total)
		case "notified":
			return sign * cmp.Compare(a.Notified, b.Notified)
		case "canceled":
			return sign * cmp.Compare(a.Canceled, b.Canceled)
		case "product":
			return sign * loose.CompareString(a.ProductName, b.ProductName)
		case "variant":
			return text(a.VariantName, b.VariantName)
		case "lastSignup":
			return text(a.LastSignup, b.LastSignup)
		case "oldestPending":
			return text(a.OldestPending, b.OldestPending)
		}
		switch {
		case a.Available == nil && b.Available == nil:
			return 0
		case a.Available == nil:
			return 1
		case b.Available == nil:
			return -1
		}
		return sign * cmp.Compare(*a.Available, *b.Available)
	}
	name := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	slices.SortStableFunc(rows, func(a, b demand) int {
		return cmp.Or(first(&a, &b), cmp.Compare(b.Total, a.Total), loose.CompareString(a.ProductName, b.ProductName), loose.CompareString(name(a.VariantName), name(b.VariantName)), exact.CompareString(a.Key, b.Key))
	})
}

// Waitlist is GET /v1/admin/waitlist/report.
func (s *Service) Waitlist() adminreq.Handler {
	return s.desk.Route(waitlistQuery(), func(c *call) error {
		out, err := s.report(c)
		if err != nil {
			return err
		}
		return c.OK(out)
	})
}

// WaitlistCSV is GET /v1/admin/waitlist/report.csv.
func (s *Service) WaitlistCSV() adminreq.Handler {
	return s.desk.Route(waitlistQuery(), func(c *call) error {
		out, err := s.report(c)
		if err != nil {
			return err
		}
		lead := "Product,Variant,SKU"
		if out.GroupBy == "product" {
			lead = "Product,Variants"
		}
		lines := []string{lead + ",Waiting now,Notified,Canceled,Unconfirmed,Legacy closed,Total signups,In stock now,Oldest waiting,Latest signup"}
		text := func(p *string) string {
			if p == nil {
				return ""
			}
			return adminreq.CSVCell(*p)
		}
		for _, r := range out.Rows {
			first := adminreq.CSVCell(r.ProductName) + "," + text(r.VariantName) + "," + text(r.SKU)
			if out.GroupBy == "product" {
				first = adminreq.CSVCell(r.ProductName) + "," + strconv.FormatInt(r.Variants, 10)
			}
			stock := ""
			if r.Available != nil {
				stock = adminreq.CSVCell(strconv.FormatInt(*r.Available, 10))
			}
			lines = append(lines, fmt.Sprintf("%s,%d,%d,%d,%d,%d,%d,%s,%s,%s", first, r.Pending, r.Notified, r.Canceled, r.Unconfirmed, r.LegacyClosed, r.Total, stock, text(r.OldestPending), text(r.LastSignup)))
		}
		return csv(c.W, "waitlist-demand-"+out.GroupBy+".csv", strings.Join(lines, "\n")+"\n")
	})
}
