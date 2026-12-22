package accounttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Owner runs SQL as the database owner.
type Owner struct {
	Exec  func(sql string) error
	Texts func(sql string) ([]string, error)
}

// arm is one side of the comparison: a database, the outside services, and the engines that take turns on them.
type arm struct {
	name    string
	owner   Owner
	fake    *Fake
	engines []engine // request n goes to engine (n + first) % len
	first   int
}

// R runs one story on one arm. Its methods record what they see; nothing is compared until the story ends.
type R struct {
	arm   *arm
	N     int // the story's number; every id derives from it
	Store string
	Slug  string
	turn  int
	start time.Time
	steps []string
	err   error
	jar   map[string]string // the browser's cookies
}

func (r *R) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
}

// ID is a row id of this story's own store. i counts within the kind.
func (r *R) ID(kind, i int) string { return ID(kind, r.N*1000+i) }

// Mail is an address of this story.
func (r *R) Mail(name string) string { return fmt.Sprintf("%s.%d@example.com", name, r.N) }

func (r *R) SQL(sql string) {
	if err := r.arm.owner.Exec(sql); err != nil {
		r.fail("%v in %s", err, sql)
	}
}

// Value is the first column of the first row, or "".
func (r *R) Value(sql string) string {
	rows, err := r.arm.owner.Texts(sql)
	if err != nil {
		r.fail("%v in %s", err, sql)
	}
	if len(rows) == 0 {
		return ""
	}
	return rows[0]
}

func (r *R) engine() engine { return r.arm.engines[(r.turn+r.arm.first)%len(r.arm.engines)] }

type raw string // SQL, not a value

// q writes a value as SQL.
func q(v any) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case raw:
		return string(x)
	case string:
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	case int, int64, bool, float64:
		return fmt.Sprint(x)
	case []string:
		out := make([]string, len(x))
		for i, s := range x {
			out[i] = q(s)
		}
		return "ARRAY[" + strings.Join(out, ", ") + "]::text[]"
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return q(string(b))
}

type M = map[string]any

const old = "2026-01-02T03:04:05Z" // before anything a request writes

// Insert seeds one row of the story's store.
func (r *R) Insert(table string, row M) {
	if _, set := row["store_id"]; !set && table != "store" && table != "admin_user" {
		row["store_id"] = r.Store
	}
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	values := make([]string, len(keys))
	for i, k := range keys {
		values[i] = q(row[k])
	}
	r.SQL(fmt.Sprintf(`INSERT INTO "%s" (%s) VALUES (%s)`, table, strings.Join(keys, ", "), strings.Join(values, ", ")))
}

// Shop creates the story's store.
func (r *R) Shop(config M) { r.shop(r.Store, r.Slug, config) }

func (r *R) shop(id, slug string, config M) {
	r.Insert("store", M{"id": id, "slug": slug, "name": "Shop & <Co>", "currency": "USD", "config": config, "created_at": old, "updated_at": old})
}

// Customer seeds a customer and returns its id. row overrides the columns.
func (r *R) Customer(i int, row M) string {
	c := M{"id": r.ID(2, i), "email": r.Mail(fmt.Sprint("c", i)), "email_verified": true, "created_at": old, "updated_at": old}
	for k, v := range row {
		c[k] = v
	}
	r.Insert("customer", c)
	return c["id"].(string)
}

// Session seeds a live session and returns its token.
func (r *R) Session(customerID, token string) string {
	r.Insert("session", M{"id": raw("gen_random_uuid()"), "customer_id": customerID, "token_hash": sha(token), "expires_at": raw("now() + interval '20 days'"), "created_at": old})
	return token
}

// Req is one request. A string Body is sent as it is; anything else as JSON.
type Req struct {
	Method, Path string
	Body         any
	H            map[string]string // "-" leaves a default header out
	As           string            // bearer token
	Browser      bool              // sends the jar, and the CSRF token it holds
	Label        string            // stands for a body that holds an altered secret
}

// Response is an answer.
type Response struct {
	Status int
	Body   string
	JSON   M
	Header http.Header
}

func (p Response) Text(path ...string) string {
	var v any = map[string]any(p.JSON)
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	s, _ := v.(string)
	return s
}

var unstable = map[string]bool{"Date": true, "Connection": true, "Keep-Alive": true, "Content-Length": true, "Transfer-Encoding": true}

func (r *R) send(e engine, req Req) (Response, string, error) {
	var body io.Reader
	switch b := req.Body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return Response{}, "", err
		}
		body = strings.NewReader(string(j))
	}
	h, err := http.NewRequest(req.Method, e.base+req.Path, body)
	if err != nil {
		return Response{}, "", err
	}
	h.Header.Set("X-Request-Id", "req-1")
	h.Header.Set("X-Store-Slug", r.Slug)
	h.Header.Set("X-Real-Ip", fmt.Sprintf("10.1.%d.%d", r.N/250, r.N%250+1))
	if req.Body != nil {
		h.Header.Set("Content-Type", "application/json")
	}
	if req.As != "" {
		h.Header.Set("Authorization", "Bearer "+req.As)
	}
	if req.Browser {
		var pairs []string
		for k, v := range r.jar {
			pairs = append(pairs, k+"="+v)
		}
		slices.Sort(pairs)
		if len(pairs) > 0 {
			h.Header.Set("Cookie", strings.Join(pairs, "; "))
		}
		if csrf := r.jar["sr_cust_csrf"]; csrf != "" {
			h.Header.Set("X-Csrf-Token", csrf)
		}
	}
	for k, v := range req.H {
		if v == "-" {
			h.Header.Del(k)
		} else {
			h.Header.Set(k, v)
		}
	}
	client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(h)
	if err != nil {
		return Response{}, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return Response{}, "", err
	}
	out := Response{Status: res.StatusCode, Body: string(b), Header: res.Header}
	_ = json.Unmarshal(b, &out.JSON)
	var heads []string
	for k, v := range res.Header {
		if !unstable[k] {
			heads = append(heads, k+": "+strings.Join(v, " | "))
		}
	}
	slices.Sort(heads)
	return out, fmt.Sprintf("%d\n%s\n%s", res.StatusCode, strings.Join(heads, "\n"), b), nil
}

func brief(v any) string {
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v)
		s = string(b)
	}
	if len(s) > 400 {
		return "<long>"
	}
	return signedToken.ReplaceAllString(s, `"<identity token>"`) // holds the time it was made
}

var signedToken = regexp.MustCompile(`"eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_.-]*"`)

// Do sends one request and records the answer.
func (r *R) Do(req Req) Response {
	out, seen, err := r.send(r.engine(), req)
	if err != nil {
		r.fail("%s %s: %v", req.Method, req.Path, err)
	}
	label := req.Label
	if label == "" {
		label = brief(req.Body)
	}
	r.steps = append(r.steps, fmt.Sprintf("%s %s %s\n%s", req.Method, req.Path, label, seen))
	r.turn++
	if req.Browser {
		for _, c := range res(out.Header).Cookies() {
			if c.MaxAge < 0 {
				delete(r.jar, c.Name)
			} else {
				r.jar[c.Name] = c.Value
			}
		}
	}
	return out
}

func res(h http.Header) *http.Response { return &http.Response{Header: h} }

func (r *R) Post(path string, body any) Response {
	return r.Do(Req{Method: "POST", Path: path, Body: body})
}
func (r *R) Get(path string) Response { return r.Do(Req{Method: "GET", Path: path}) }

// Together sends requests at the same time, over all engines of the arm, and records the answers without their order.
func (r *R) Together(reqs ...Req) []Response {
	out, seen := make([]Response, len(reqs)), make([]string, len(reqs))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, req := range reqs {
		e := r.engine()
		r.turn++
		wg.Go(func() {
			p, s, err := r.send(e, req)
			if err != nil {
				mu.Lock()
				r.fail("%s: %v", req.Path, err)
				mu.Unlock()
			}
			out[i], seen[i] = p, fmt.Sprintf("%s %s\n%s", req.Method, req.Path, s)
		})
	}
	wg.Wait()
	slices.SortFunc(seen, func(a, b string) int { return strings.Compare(mask(a), mask(b)) })
	r.steps = append(r.steps, "together\n"+strings.Join(seen, "\n"))
	return out
}

// Job runs a background job on the next engine.
func (r *R) Job(path string, query url.Values) {
	e := r.engine()
	r.turn++
	p, err := http.Get(e.jobs + path + "?" + query.Encode())
	if err != nil {
		r.fail("job %s: %v", path, err)
		return
	}
	defer p.Body.Close()
	b, _ := io.ReadAll(p.Body)
	r.steps = append(r.steps, fmt.Sprintf("job %s\n%d %s", path, p.StatusCode, strings.TrimSpace(string(b))))
}

func (r *R) lastMail(kind, to string) string {
	return r.Value("SELECT payload ->> 'text' FROM email_outbox WHERE kind = " + q(kind) + " AND recipient = " + q(to) + " ORDER BY created_at DESC LIMIT 1")
}

var tokenInLink = regexp.MustCompile(`token=([A-Za-z0-9_.-]+)`)
var codeInMail = regexp.MustCompile(`\n([0-9]{6})\n`)
var linkInMail = regexp.MustCompile(`https://[^/]+(/v1/shop/[^\s)]+)`)

func submatch(p *regexp.Regexp, s string) string {
	if m := p.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return "none-token-none-token-none"
}

// Token is the token of the newest mail of a kind; Code its sign-in code; Link the path of its API link.
func (r *R) Token(kind, to string) string { return submatch(tokenInLink, r.lastMail(kind, to)) }
func (r *R) Code(to string) string        { return submatch(codeInMail, r.lastMail("magic_link", to)) }
func (r *R) Link(kind, to string) string {
	return strings.ReplaceAll(submatch(linkInMail, r.lastMail(kind, to)), "&amp;", "&")
}
