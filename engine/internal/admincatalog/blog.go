package admincatalog

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/bloghtml"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	blogContract   = "revision-v1"
	createContract = "audit-receipt-v1"
	postSelect     = `select id::text, store_id::text, title, slug, excerpt, body, body_html, author_name, reading_time, featured_asset_id::text, tags::text, is_published, publish_date, seo_title,
		seo_description, created_at, updated_at from blog_post where id = $1`
)

type post struct {
	id, store, title, slug                                         string
	excerpt, body, html, author, featured, tags, seoTitle, seoText *string
	reading                                                        *int64
	published                                                      bool
	publishDate                                                    *time.Time
	created, updated                                               time.Time
}

func readPost(ctx context.Context, tx *tenancy.Tx, id, suffix string) (*post, error) {
	var p post
	err := tx.QueryRow(ctx, postSelect+suffix, id).Scan(&p.id, &p.store, &p.title, &p.slug, &p.excerpt, &p.body, &p.html, &p.author, &p.reading, &p.featured, &p.tags, &p.published, &p.publishDate,
		&p.seoTitle, &p.seoText, &p.created, &p.updated)
	if tenancy.NoRows(err) {
		return nil, errMissing
	}
	return &p, err
}

func (p *post) fields() (obj, error) {
	tags, err := jsval.Canonical(p.tags)
	return obj{kv("id", p.id), kv("storeId", p.store), kv("title", p.title), kv("slug", p.slug), kv("excerpt", p.excerpt), kv("body", p.body), kv("bodyHtml", p.html), kv("authorName", p.author),
		kv("readingTime", p.reading), kv("featuredAssetId", p.featured), kv("tags", tags), kv("isPublished", p.published), kv("publishDate", jsval.ISOOrNil(p.publishDate)), kv("seoTitle", p.seoTitle),
		kv("seoDescription", p.seoText), kv("createdAt", jsval.ISO(p.created)), kv("updatedAt", jsval.ISO(p.updated))}, err
}

// revision is the hash of the values with their names in dictionary order. The editor sends it back, and create receipts of
// both engines compare it, so its bytes are part of the contract.
func revision(f obj) (string, error) {
	f = slices.SortedFunc(slices.Values(f), func(a, b jsval.Field) int { return strings.Compare(strings.ToLower(a.Key), strings.ToLower(b.Key)) })
	b, err := jsonx.Marshal(f)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), err
}

func (p *post) revision() (string, error) {
	f, err := p.fields()
	if err != nil {
		return "", err
	}
	return revision(f)
}

var cursorID = regexp.MustCompile(`(?i)^[0-9a-f-]{36}$`)

// Posts is GET /v1/admin/blog, newest first. The cursor of the next page is "<created>|<id>". It carries milliseconds and the
// column microseconds, so both the order and the comparison are in milliseconds (#509).
func (s *Service) Posts() Handler {
	type row struct {
		ID          string          `json:"id"`
		Title       string          `json:"title"`
		Slug        string          `json:"slug"`
		IsPublished bool            `json:"isPublished"`
		PublishDate *string         `json:"publishDate"`
		AuthorName  *string         `json:"authorName"`
		ReadingTime *int64          `json:"readingTime"`
		Tags        json.RawMessage `json:"tags"`
		CreatedAt   string          `json:"createdAt"`

		publish *time.Time
		tags    *string
		created time.Time
	}
	query := reqin.Shape(field("limit", counted(500, 1, 500)), field("cursor", reqin.Optional(reqin.String(reqin.Max(200)))))
	return s.route(input{query: query}, func(c *call) error {
		var at *time.Time
		var id *string
		if cursor := c.query.Text("cursor"); cursor != "" {
			parts := strings.Split(cursor, "|")
			t, err := time.Parse(time.RFC3339Nano, parts[0])
			if err != nil || len(parts) < 2 || !cursorID.MatchString(parts[1]) {
				return refuse(http.StatusBadRequest, "invalid cursor")
			}
			t = t.UTC().Truncate(time.Millisecond)
			at, id = &t, &parts[1]
		}
		limit := int(c.query.Int("limit"))
		var rows []row
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = scan(ctx, tx, func(r *row) []any {
				return []any{&r.ID, &r.Title, &r.Slug, &r.IsPublished, &r.publish, &r.AuthorName, &r.ReadingTime, &r.tags, &r.created}
			}, `select id::text, title, slug, is_published, publish_date, author_name, reading_time, tags::text, created_at from blog_post
				where $1::timestamptz is null or (date_trunc('milliseconds', created_at), id) < ($1, $2::text::uuid) order by date_trunc('milliseconds', created_at) desc, id desc limit $3`, at, id, limit+1)
			return err
		}); err != nil {
			return err
		}
		var next *string
		if len(rows) > limit {
			rows = rows[:limit]
			last := rows[limit-1]
			text := jsval.ISO(last.created) + "|" + last.ID
			next = &text
		}
		for i := range rows {
			r := &rows[i]
			var err error
			if r.Tags, err = jsval.Canonical(r.tags); err != nil {
				return err
			}
			r.PublishDate, r.CreatedAt = jsval.ISOOrNil(r.publish), jsval.ISO(r.created)
		}
		return c.ok(obj{kv("items", rows), kv("nextCursor", next), kv("seoContract", blogContract), kv("createContract", createContract)})
	})
}

func postShape() []reqin.Field {
	return []reqin.Field{field("title", reqin.String(reqin.Min(1))), field("slug", anyText), field("excerpt", anyText), field("body", anyText), field("authorName", anyText),
		field("tags", reqin.Optional(reqin.Array(reqin.String()))), field("isPublished", reqin.Optional(reqin.Bool())), field("publishDate", reqin.Nullish(dateTime)), field("seoTitle", anyText),
		field("seoDescription", anyText), field("featuredAssetId", reqin.Nullish(reqin.String(reqin.UUID())))}
}

var createKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// receiptID names the audit row that remembers a create request, one per store and key.
func receiptID(store, key string) string {
	sum := sha256.Sum256([]byte("sellright:blog-create:v1\x00" + store + "\x00" + key))
	h := hex.EncodeToString(sum[:])
	return h[:8] + "-" + h[8:12] + "-8" + h[13:16] + "-a" + h[17:20] + "-" + h[20:32]
}

type receipt struct {
	RequestHash string `json:"requestHash"`
	PostID      string `json:"postId"`
	Slug        string `json:"slug"`
}

// readReceipt returns nil, false for no row, and nil, true for a row that is something else.
func readReceipt(ctx context.Context, tx *tenancy.Tx, id string) (r *receipt, taken bool, err error) {
	var entity, action string
	var data *string
	err = tx.QueryRow(ctx, "select entity, action, data::text from audit_log where id = $1", id).Scan(&entity, &action, &data)
	if tenancy.NoRows(err) {
		return nil, false, nil
	}
	if err != nil || entity != "blog_post" || action != "idempotent_create" || data == nil {
		return nil, true, err
	}
	r = &receipt{}
	if json.Unmarshal([]byte(*data), r) != nil {
		return nil, true, nil
	}
	return r, true, nil
}

// blogSlug normalises a slug; the storefront's old addresses allowed 200 characters.
func blogSlug(raw string) (string, error) {
	s := strings.TrimRight(dashed(raw, 200), "-")
	if s == "" {
		return "", refuse(http.StatusBadRequest, "slug must contain at least one letter or number")
	}
	return s, nil
}

func slugTaken(slug string) error {
	return coded(http.StatusConflict, "blog_slug_taken", "", fmt.Sprintf(`A blog post with slug "%s" already exists. Choose a different slug.`, slug))
}

// freeSlug refuses a slug another post uses. The author chooses another; nothing is appended silently.
func freeSlug(ctx context.Context, tx *tenancy.Tx, slug string, except *string) error {
	taken, err := exists(ctx, tx, "select 1 from blog_post where store_id = $1 and slug = $2 and ($3::text::uuid is null or id <> $3::text::uuid) limit 1", tx.StoreID(), slug, except)
	if err != nil || !taken {
		return err
	}
	return slugTaken(slug)
}

// raced gives a writer that lost a race for a slug the same answer.
func raced(err error, slug string) error {
	if tenancy.SQLState(err) == "23505" && strings.Contains(tenancy.PgMessage(err), `"blog_store_slug"`) {
		return slugTaken(slug)
	}
	return err
}

// ownImage locks a featured image against deletion. The foreign key alone accepts another store's image.
func ownImage(ctx context.Context, tx *tenancy.Tx, id *string) error {
	if id == nil {
		return nil
	}
	ok, err := exists(ctx, tx, "select 1 from asset where store_id = $1 and id = $2 for key share", tx.StoreID(), *id)
	if err != nil || ok {
		return err
	}
	return refuse(http.StatusNotFound, "featured asset not found in this store")
}

func cleanTags(list []any) (string, error) {
	tags := texts(list)
	for i := range tags {
		tags[i] = jsnum.Trim(tags[i])
	}
	b, err := jsonx.Marshal(slices.DeleteFunc(tags, func(t string) bool { return t == "" }))
	return string(b), err
}

// CreatePost is POST /v1/admin/blog. With an Idempotency-Key a repeated request returns the first post; the audit row is the
// receipt.
func (s *Service) CreatePost() Handler {
	return s.route(writing("", reqin.Shape(postShape()...)), func(c *call) error {
		b := c.body
		key, keyed := auth.Header(c.Request, "Idempotency-Key")
		if keyed && !createKey.MatchString(key) {
			return refuse(http.StatusBadRequest, "invalid idempotency key")
		}
		raw := b.Text("slug")
		if jsnum.Trim(raw) == "" {
			raw = b.Text("title")
		}
		slug, err := blogSlug(raw)
		if err != nil {
			return err
		}
		html := bloghtml.Sanitize(b.Text("body")) // before the transaction: it can take a while and must hold no lock
		excerpt := jsnum.Trim(b.Text("excerpt"))
		if excerpt == "" {
			excerpt = bloghtml.Excerpt(html)
		}
		tags, err := cleanTags(b.List("tags"))
		if err != nil {
			return err
		}
		publish, err := c.instant("publishDate")
		if err != nil {
			return err
		}
		if !b.Has("publishDate") && b.Flag("isPublished") {
			now := s.nowMS()
			publish = &now
		}
		hash, err := revision(without(b))
		if err != nil {
			return err
		}
		var id string
		err = s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			record := receiptID(tx.StoreID(), key)
			if keyed {
				h, _ := hex.DecodeString(strings.ReplaceAll(record, "-", "")[:16])
				if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", int64(binary.BigEndian.Uint64(h))); err != nil {
					return err
				}
				prior, taken, err := readReceipt(ctx, tx, record)
				if err != nil {
					return err
				}
				if taken {
					if prior == nil || prior.RequestHash != hash || prior.PostID == "" {
						return refuse(http.StatusConflict, "idempotency key belongs to a different create request")
					}
					if ok, err := exists(ctx, tx, "select 1 from blog_post where id = $1", prior.PostID); err != nil || !ok {
						return orElse(err, refuse(http.StatusConflict, "the recorded post was deleted; this key will not recreate it"))
					}
					id, slug = prior.PostID, prior.Slug
					return nil
				}
			}
			if err := ownImage(ctx, tx, b.Ptr("featuredAssetId")); err != nil {
				return err
			}
			if err := freeSlug(ctx, tx, slug, nil); err != nil {
				return err
			}
			// The author name stays empty when none was sent: a default from the login would publish a staff address.
			if err := tx.QueryRow(ctx, `insert into blog_post (store_id, title, slug, excerpt, body, body_html, author_name, reading_time, tags, is_published, publish_date, seo_title, seo_description, featured_asset_id)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9::text::jsonb, $10, $11, $12, $13, $14) returning id::text`, tx.StoreID(), b.Text("title"), slug, excerpt, b.Ptr("body"), html, b.Text("authorName"),
				bloghtml.ReadingMinutes(html), tags, b.Flag("isPublished"), publish, b.Ptr("seoTitle"), b.Ptr("seoDescription"), b.Ptr("featuredAssetId")).Scan(&id); err != nil {
				return err
			}
			if keyed {
				data, err := jsonx.Marshal(receipt{hash, id, slug})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into audit_log (id, store_id, actor, entity, entity_id, action, data) values ($1, $2, $3, 'blog_post', $4, 'idempotent_create', $5::text::jsonb)`,
					record, tx.StoreID(), c.actor, id, string(data)); err != nil {
					return err
				}
			}
			s.Cache.QueueBlog(ctx, tx, c.st.Slug, slug)
			return nil
		})
		if err != nil {
			return raced(err, slug)
		}
		return c.ok(obj{kv("id", id), kv("slug", slug)})
	})
}

// PostReceipt is GET /v1/admin/blog/requests/{key}: what became of a create request whose answer was lost.
func (s *Service) PostReceipt() Handler {
	return s.route(input{param: "key", id: reqin.String(reqin.Pattern(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`))}, func(c *call) error {
		var r *receipt
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			r, _, err = readReceipt(ctx, tx, receiptID(tx.StoreID(), c.id))
			return err
		}); err != nil {
			return err
		}
		if r == nil || r.RequestHash == "" || r.PostID == "" || r.Slug == "" {
			return refuse(http.StatusNotFound, "create receipt not found")
		}
		return c.ok(obj{kv("storeId", c.st.StoreID), kv("id", r.PostID), kv("slug", r.Slug), kv("requestHash", r.RequestHash)})
	})
}

var uuidParam = reqin.String(reqin.UUID())

const noPost = "post not found"

// Post is GET /v1/admin/blog/{id}. featuredAssetPath serves the editor's preview; the revision covers the stored row alone.
func (s *Service) Post() Handler {
	return s.route(input{param: "id", id: uuidParam}, func(c *call) error {
		var p *post
		var path *string
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if p, err = readPost(ctx, tx, c.id, ""); err != nil || p.featured == nil {
				return err
			}
			if err = tx.QueryRow(ctx, "select path from asset where id = $1", *p.featured).Scan(&path); tenancy.NoRows(err) {
				err = nil
			}
			return err
		}); err != nil {
			return found(err, noPost)
		}
		out, err := p.fields()
		if err != nil {
			return err
		}
		rev, err := revision(out)
		if err != nil {
			return err
		}
		return c.ok(append(out, kv("featuredAssetPath", path), kv("seoRevision", rev), kv("seoContract", blogContract)))
	})
}

var postColumns = []column{{"title", "title", ""}, {"authorName", "author_name", ""}, {"seoTitle", "seo_title", ""}, {"seoDescription", "seo_description", ""},
	{"featuredAssetId", "featured_asset_id", ""}, {"isPublished", "is_published", ""}}

// UpdatePost is PATCH /v1/admin/blog/{id}. The row is locked before its revision is compared, in the transaction that writes.
func (s *Service) UpdatePost() Handler {
	shape := postShape()
	for i := range shape {
		shape[i].Type = reqin.Optional(shape[i].Type)
	}
	in := writing("id", reqin.Shape(append(shape, field("expectedRevision", reqin.Optional(reqin.String(reqin.Pattern(`^[a-f0-9]{64}$`)))))...))
	in.id = uuidParam
	return s.route(in, func(c *call) error {
		b := c.body
		slug := ""
		var err error
		if b.Has("slug") {
			if slug, err = blogSlug(b.Text("slug")); err != nil {
				return err
			}
		}
		html := ""
		if b.Has("body") {
			html = bloghtml.Sanitize(b.Text("body"))
		}
		tags, err := cleanTags(b.List("tags"))
		if err != nil {
			return err
		}
		publish, err := c.instant("publishDate")
		if err != nil {
			return err
		}
		var rev string
		err = s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			p, err := readPost(ctx, tx, c.id, " for update")
			if err != nil {
				return err
			}
			if b.Has("expectedRevision") {
				if current, err := p.revision(); err != nil || current != b.Text("expectedRevision") {
					return orElse(err, refuse(http.StatusConflict, "blog revision conflict; read and review the current post"))
				}
			}
			if err := ownImage(ctx, tx, b.Ptr("featuredAssetId")); err != nil {
				return err
			}
			sets, args, err := changes(b, postColumns, []any{c.id})
			if err != nil {
				return err
			}
			set := func(name string, v any, cast string) {
				args = append(args, v)
				sets = append(sets, name+" = $"+quantity(len(args))+cast)
			}
			if b.Has("tags") {
				set("tags", tags, "::text::jsonb")
			}
			if b.Has("slug") && b.Text("slug") != p.slug && slug != p.slug { // an imported slug that does not change is left as it is
				if err := freeSlug(ctx, tx, slug, &c.id); err != nil {
					return err
				}
				set("slug", slug, "")
			}
			excerpt := b.Ptr("excerpt")
			if b.Has("body") {
				set("body", b.Text("body"), "")
				set("body_html", html, "")
				set("reading_time", bloghtml.ReadingMinutes(html), "")
				if excerpt != nil && jsnum.Trim(*excerpt) == "" || excerpt == nil && (p.excerpt == nil || *p.excerpt == "") {
					made := bloghtml.Excerpt(html)
					excerpt = &made
				}
			}
			if excerpt != nil {
				set("excerpt", *excerpt, "")
			}
			if b.Has("publishDate") {
				set("publish_date", publish, "")
			} else if b.Flag("isPublished") && p.publishDate == nil {
				set("publish_date", s.nowMS(), "")
			}
			if len(sets) == 0 {
				return refuse(http.StatusBadRequest, "no editable blog fields")
			}
			if _, err := tx.Exec(ctx, "update blog_post set "+strings.Join(sets, ", ")+" where id = $1", args...); err != nil {
				return err
			}
			after, err := readPost(ctx, tx, c.id, "")
			if err != nil {
				return err
			}
			s.Cache.QueueBlog(ctx, tx, c.st.Slug, p.slug, after.slug)
			rev, err = after.revision()
			return err
		})
		if err != nil {
			return found(raced(err, slug), noPost)
		}
		return c.ok(obj{kv("id", c.id), kv("seoRevision", rev)})
	})
}

// DeletePost is DELETE /v1/admin/blog/{id}.
func (s *Service) DeletePost() Handler {
	in := writing("id", nil)
	in.id = uuidParam
	return s.route(in, func(c *call) error {
		if err := s.tx(c, func(ctx context.Context, tx *tenancy.Tx) error {
			var slug string
			err := tx.QueryRow(ctx, "delete from blog_post where id = $1 returning slug", c.id).Scan(&slug)
			if tenancy.NoRows(err) {
				return errMissing
			}
			if err == nil {
				s.Cache.QueueBlog(ctx, tx, c.st.Slug, slug)
			}
			return err
		}); err != nil {
			return found(err, noPost)
		}
		return c.ok(obj{kv("id", c.id)})
	})
}
