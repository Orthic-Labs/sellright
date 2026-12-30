package accounttest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const retryShown = "Retry-After: <n>\n"

func sha(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

// Transcript is a story as it is compared. Two runs differ in what chance and the clock make up. Each made-up value gets a
// name in the order it first appears, a value's hash is named after the value, and a time near the run becomes minutes from
// its start. So a row that holds the hash of a token the shopper was given reads the same in both, and only then.
type Transcript struct {
	Name  string
	Steps []string
	Rows  map[string][]string
	Calls []string
}

var (
	uuidShape = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	seededID  = "-0000-4000-8000-0000"
	secret    = regexp.MustCompile(`[A-Za-z0-9_-]{16,}`)
	hexToken  = regexp.MustCompile(`^(?:[0-9a-f]{64}|[0-9a-f]{32})$`)
	timestamp = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)`)
	epochMS   = regexp.MustCompile(`\b\d{13}\b`)
	argon     = regexp.MustCompile(`(\$argon2id\$v=19\$m=19456,t=2,p=1\$)[A-Za-z0-9+/]{22}\$[A-Za-z0-9+/]{43}`)
	fedLink   = regexp.MustCompile(`(token=|"token":")([A-Za-z0-9_-]{100,})\.([A-Za-z0-9_-]{43})`)
	retryIn   = regexp.MustCompile(`try again in \d+s`)
	retryHead = regexp.MustCompile(`(?m)^Retry-After: \d{2,}$`)
	maxAge    = regexp.MustCompile(`Max-Age=(\d{5,})`)
	publicKey = regexp.MustCompile(`"public_key": "[^"]{40,}"`)
	licence   = regexp.MustCompile(`SR-[A-Z0-9]+-[0-9A-F]{32}`)
	mailCode  = regexp.MustCompile(`Your sign-in code: (\d{6})`)
	// What this engine adds on purpose (#250): wrong guesses counted on the code, and a line for whoever did not register.
	added = regexp.MustCompile(`"misses": \d+(, )?|(<p style=\\"[^>]*>)?If you didn't create this account, [^.]*\.(</p>)?(\\n)*`)
)

// A sign-in by provider or mail also hands out a proof to add a passkey (#770): a member of the answer, a nonce cookie and a
// token row. The recordings are older. Only those routes are stripped, so that one from anywhere else still shows.
var (
	provenSignIn = regexp.MustCompile(`^/v1/shop/auth/(google|apple|federated/confirm|magic-link/consume(-code)?)$`)
	proofMember  = regexp.MustCompile(`,"passkeyProof":"[A-Za-z0-9_-]{43}"`)
	proofCookie  = regexp.MustCompile(`sr_pk_nonce=[A-Za-z0-9_-]{43}; HttpOnly; Path=/; Max-Age=300; SameSite=Strict(; Secure)? \| `)
)

func withoutProof(seen string) string {
	return proofCookie.ReplaceAllString(proofMember.ReplaceAllString(seen, ""), "")
}

func made(s string) bool { // a token either engine makes: 43 or 22 characters of base64url, or 64 or 32 of hex
	return len(s) == 43 || len(s) == 22 || hexToken.MatchString(s)
}

func mask(s string) string {
	s = licence.ReplaceAllString(s, "<licence>")
	s = uuidShape.ReplaceAllStringFunc(s, func(u string) string {
		if strings.Contains(u, seededID) {
			return u
		}
		return "<id>"
	})
	return secret.ReplaceAllStringFunc(s, func(t string) string {
		if made(t) {
			return fmt.Sprint("<secret", len(t), ">")
		}
		return t
	})
}

type namer struct {
	start  time.Time
	names  map[string]string
	hashes map[string]string // sha256 of a value already named
	n      map[string]int
}

func (n *namer) name(kind, value string) string {
	if s := n.names[value]; s != "" {
		return s
	}
	if s := n.hashes[value]; s != "" {
		return s
	}
	n.n[kind]++
	s := fmt.Sprintf("<%s%d>", kind, n.n[kind])
	n.names[value], n.hashes[sha(value)] = s, "<sha "+s+">"
	return s
}

// clock writes a time near the run as minutes from its start, in steps of five: a story may take a few minutes on a busy
// machine, and what it sets to expire is due that much later.
func (n *namer) clock(s string) string {
	near := func(t time.Time) (string, bool) {
		const step = 5 * time.Minute
		d := t.Sub(n.start)
		return fmt.Sprintf("<%+dm>", int64(math.Floor(float64(d+2*time.Second)/float64(step)))*5), d.Abs() < 50*24*time.Hour
	}
	s = timestamp.ReplaceAllStringFunc(s, func(m string) string {
		t, err := time.Parse(time.RFC3339, m)
		if err != nil {
			return m
		}
		if text, ok := near(t); ok {
			return text
		}
		return t.UTC().Format(time.RFC3339Nano)
	})
	for _, layout := range []string{time.DateOnly, "January 2, 2006"} { // a day on its own: a file name, a letter
		s = strings.ReplaceAll(s, n.start.UTC().Format(layout), "<today>")
	}
	return epochMS.ReplaceAllStringFunc(s, func(m string) string {
		ms, _ := strconv.ParseInt(m, 10, 64)
		if text, ok := near(time.UnixMilli(ms)); ok {
			return text
		}
		return m
	})
}

// prepare removes what needs no name.
func (n *namer) prepare(s string) string {
	s = fedLink.ReplaceAllStringFunc(s, func(m string) string { // show what a signed link says
		part := fedLink.FindStringSubmatch(m)
		b, err := base64.RawURLEncoding.DecodeString(part[2])
		if err != nil {
			return m
		}
		return part[1] + "<signed " + strings.ReplaceAll(string(b), `"`, "'") + ">"
	})
	s = publicKey.ReplaceAllStringFunc(s, func(m string) string { return fmt.Sprintf(`"public_key": "<%d>"`, len(m)) }) // made per test process; a later sign-in uses it
	s = argon.ReplaceAllString(s, "$1<hash>")
	s = added.ReplaceAllString(s, "")
	s = retryIn.ReplaceAllString(s, "try again in <n>s")
	s = retryHead.ReplaceAllString(s, strings.TrimSuffix(retryShown, "\n"))
	s = maxAge.ReplaceAllStringFunc(s, func(m string) string {
		v, _ := strconv.Atoi(m[len("Max-Age="):])
		return fmt.Sprintf("Max-Age=~%dm", (v+30)/60)
	})
	return n.clock(s)
}

func (n *namer) text(s string) string {
	s = licence.ReplaceAllStringFunc(s, func(k string) string { return n.name("licence", k) })
	s = uuidShape.ReplaceAllStringFunc(s, func(u string) string {
		if strings.Contains(u, seededID) {
			return u
		}
		return n.name("id", u)
	})
	return secret.ReplaceAllStringFunc(s, func(t string) string {
		if made(t) {
			return n.name("secret", t)
		}
		return t
	})
}

func (r *R) finish(name string, tables []string) (*Transcript, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.loose {
		tables = nil
	}
	n := &namer{start: r.start, names: map[string]string{}, hashes: map[string]string{}, n: map[string]int{}}
	rows := map[string][]string{}
	var customers []string
	for _, table := range tables {
		columns := "to_jsonb(x)"
		if table == "rate_limit_attempt" {
			columns += " - 'id'"
		}
		if table == "collection" { // the place of a collection came after the recordings, and is empty in all of them
			columns += " - CASE WHEN x.position IS NULL THEN 'position' ELSE '' END - CASE WHEN x.share_key IS NULL THEN 'share_key' ELSE '' END"
		}
		list, err := r.arm.owner.Texts(`SELECT (` + columns + `)::text FROM "` + table + `" x`)
		if err != nil {
			return nil, err
		}
		for _, row := range list {
			if table == "customer_token" && strings.Contains(row, `"signIn": true`) {
				continue // see provenSignIn
			}
			if table == "customer" {
				var c struct{ ID string }
				_ = json.Unmarshal([]byte(row), &c)
				customers = append(customers, c.ID)
			}
			rows[table] = append(rows[table], n.prepare(row))
		}
	}
	// A sign-in code is short, so it is found by where it stands, and its stored hash by what it is made of.
	codes := []string{}
	for _, row := range rows["email_outbox"] {
		for _, m := range mailCode.FindAllStringSubmatch(row, -1) {
			if !slices.Contains(codes, m[1]) {
				codes = append(codes, m[1])
			}
		}
	}
	for _, c := range codes {
		for _, id := range customers {
			n.hashes[sha("magic-link-code:"+id+":"+c)] = "<hash of the mailed code>"
		}
	}
	plain := func(s string) string {
		for _, c := range codes {
			s = strings.ReplaceAll(s, c, "<code>")
		}
		return s
	}
	t := &Transcript{Name: name, Rows: map[string][]string{}}
	for _, s := range r.steps {
		t.Steps = append(t.Steps, strings.ToValidUTF8(plain(n.text(n.prepare(s))), "\uFFFD")) // as a recording holds it
	}
	for _, table := range tables {
		list := rows[table]
		if len(list) == 0 {
			continue
		}
		slices.SortStableFunc(list, func(a, b string) int { return strings.Compare(mask(plain(n.known(a))), mask(plain(n.known(b)))) })
		for _, row := range list {
			t.Rows[table] = append(t.Rows[table], plain(n.text(row)))
		}
	}
	r.arm.fake.mu.Lock()
	defer r.arm.fake.mu.Unlock()
	for _, c := range r.arm.fake.calls {
		t.Calls = append(t.Calls, n.text(n.prepare(c)))
	}
	slices.Sort(t.Calls)
	return t, nil
}

// known replaces only values that have a name already, so that rows sort by what the story knows of them.
func (n *namer) known(s string) string {
	replace := func(v string) string {
		if x := n.names[v]; x != "" {
			return x
		}
		if x := n.hashes[v]; x != "" {
			return x
		}
		return v
	}
	return secret.ReplaceAllStringFunc(uuidShape.ReplaceAllStringFunc(s, replace), replace)
}

// diff describes the first differences, or is "".
var sheerKey = regexp.MustCompile(`"(?:webhookSecret|clientSecret)": "(?:\\.|[^"\\])*"(?:, )?`)

// withoutKeys leaves SheerID's keys out. The TypeScript engine kept them in the settings, this one seals them (#685).
func withoutKeys(table string, rows []string) (out []string) {
	for _, r := range rows {
		switch {
		case table == "store":
			r = strings.ReplaceAll(sheerKey.ReplaceAllString(r, ""), ", }", "}")
		case table == "store_secret" && strings.Contains(r, `"provider": "sheerid"`):
			continue
		}
		out = append(out, r)
	}
	return out
}

func (want *Transcript) diff(got *Transcript) string {
	var out strings.Builder
	for i := range max(len(want.Steps), len(got.Steps)) {
		var w, g string
		if i < len(want.Steps) {
			w = want.Steps[i]
		}
		if i < len(got.Steps) {
			g = got.Steps[i]
		}
		if !strings.Contains(w, retryShown) && strings.Contains(w, "\n429\n") { // the first engine named the wait in the message only (#647)
			g = strings.Replace(g, retryShown, "", 1)
		}
		if w != g {
			fmt.Fprintf(&out, "step %d\n want: %s\n  got: %s\n", i+1, clip(w, g), clip(g, w))
			if out.Len() > 6000 {
				break
			}
		}
	}
	tables := map[string]bool{}
	for t := range want.Rows {
		tables[t] = true
	}
	for t := range got.Rows {
		tables[t] = true
	}
	for t := range tables {
		was, is := withoutKeys(t, want.Rows[t]), withoutKeys(t, got.Rows[t])
		w, g := lacking(was, is), lacking(is, was)
		for i := range max(len(w), len(g)) {
			var a, b string
			if i < len(w) {
				a = w[i]
			}
			if i < len(g) {
				b = g[i]
			}
			fmt.Fprintf(&out, "%s\n want: %s\n  got: %s\n", t, clip(a, b), clip(b, a))
			if out.Len() > 9000 {
				return out.String()
			}
		}
	}
	if !slices.Equal(want.Calls, got.Calls) {
		fmt.Fprintf(&out, "outside calls\n want: %q\n  got: %q\n", lacking(want.Calls, got.Calls), lacking(got.Calls, want.Calls))
	}
	return out.String()
}

// lacking returns the rows of a that b does not have, counting repeats.
func lacking(a, b []string) (out []string) {
	left := map[string]int{}
	for _, s := range b {
		left[s]++
	}
	for _, s := range a {
		if left[s]--; left[s] < 0 {
			out = append(out, s)
		}
	}
	return out
}

// clip shows s around its first difference from other.
func clip(s, other string) string {
	i := 0
	for i < len(s) && i < len(other) && s[i] == other[i] {
		i++
	}
	from := max(0, i-120)
	if strings.IndexByte(s, '\n') > 0 && len(s) < 900 {
		return s
	}
	return fmt.Sprintf("[%d] …%s…", i, s[from:min(len(s), from+500)])
}
