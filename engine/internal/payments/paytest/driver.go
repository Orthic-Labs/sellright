package paytest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Owner runs SQL as the database owner.
type Owner struct {
	Exec  func(sql string) error
	Texts func(sql string, args ...any) ([]string, error)
}

const (
	masterKey     = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff" // synthetic, like every key here
	webhookSecret = "whsec_synthetic_test"
	nmiSigningKey = "synthetic-signing-key"
	adminToken    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	staffToken    = "1123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	maxStores     = 160
)

// ID is a seeded row's id: both engines and the comparison see the same one.
func ID(kind, n int) string { return fmt.Sprintf("%08x-0000-4000-8000-0000%08x", kind, n) }

func accountsJSON() string {
	var rows []map[string]string
	for n := 1; n <= maxStores; n++ {
		for _, a := range []map[string]string{
			{"accountId": "acct", "mode": "test", "nmiEnvironment": "sandbox", "privateKey": nmiSigningKey},
			{"accountId": "livea", "mode": "live", "privateKey": nmiSigningKey + "-live"},
		} {
			a["storeId"], a["method"], a["securityKey"] = ID(1, n), "nmi", "synthetic-not-a-key"
			rows = append(rows, a)
		}
	}
	for i := range sezzleStories() {
		store := ID(1, firstSezzle+i)
		rows = append(rows, map[string]string{"accountId": "acct", "mode": "test", "storeId": store, "method": "nmi", "nmiEnvironment": "sandbox", "privateKey": nmiSigningKey, "securityKey": "synthetic-not-a-key"},
			map[string]string{"accountId": "szacct", "mode": "test", "storeId": store, "method": "sezzle", "publicKey": "sz-public", "privateKey": sezzleKey})
	}
	return text(rows)
}

// Engine is one engine process.
type Engine struct {
	Kind       string // ts or go
	Port, Jobs int
	Command    []string
	Dir        string
	Env        []string
	cmd        *exec.Cmd
	log        *os.File
}

func (e *Engine) Start(logPath string) error {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	e.log = f
	e.cmd = exec.Command(e.Command[0], e.Command[1:]...)
	e.cmd.Dir, e.cmd.Env, e.cmd.Stdout, e.cmd.Stderr = e.Dir, e.Env, f, f
	e.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := e.cmd.Start(); err != nil {
		return err
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/none", e.Port))
		if err == nil {
			res.Body.Close()
			if res, err = http.Get(fmt.Sprintf("http://127.0.0.1:%d/", e.Jobs)); err == nil {
				res.Body.Close()
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New(e.Kind + " engine did not start; see " + logPath)
}

// Kill ends the process as a crash does.
func (e *Engine) Kill() {
	if e.cmd != nil && e.cmd.Process != nil {
		_ = syscall.Kill(-e.cmd.Process.Pid, syscall.SIGKILL)
		_ = e.cmd.Wait()
		e.log.Close()
		e.cmd = nil
	}
}

// Env is what both engines run with.
func Env(databaseURL, fake string, port, jobs int) []string {
	return []string{"NODE_ENV=test", "HOST=127.0.0.1", fmt.Sprintf("PORT=%d", port), fmt.Sprintf("PAY_JOBS_PORT=%d", jobs), "PAY_FAKE=" + fake, "DATABASE_URL=" + databaseURL,
		"JOBS_ENABLED=0", "RATE_LIMIT_BACKEND=memory", "PGPOOL_MAX=6", "PGJOBS_POOL_MAX=2", "PGLOCKS_POOL_MAX=1", "PGADVISORY_POOL_MAX=4", "TRUSTED_PROXY_HEADER=x-real-ip",
		"SELLRIGHT_MASTER_KEY=" + masterKey, "STRIPE_SECRET_KEY_TEST=sk_test_synthetic", "STRIPE_PUBLISHABLE_KEY_TEST=pk_test_synthetic", "STRIPE_WEBHOOK_SECRET_TEST=" + webhookSecret,
		"STOREFRONT_URL=https://default.example.com", "SMTP_FROM=orders@default.example.com", "GATEWAY_ACCOUNTS_JSON=" + accountsJSON(),
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
}

// Arm is one side of the comparison: a database, a provider and the engines that take turns on them.
type Arm struct {
	Name    string
	Owner   Owner
	Fake    *Fake
	Engines []*Engine // request n goes to engine (n + First) % len
	First   int
	LogDir  string

	jobRefusals int // jobs that got no database connection; the engines do not log those
}

// R runs one scenario on one arm. Its methods record what they see; nothing is compared until the scenario ends.
type R struct {
	arm       *Arm
	N         int // the scenario's number; every id derives from it
	Store     string
	Slug      string
	Code      string // the order most steps are about
	Now       time.Time
	turn      int
	start     time.Time
	pauses    []pause
	committed string // the body of the last order edit
	log       []entry
	Last      Response
	Err       error
	masks     []mask
	// chance: the engines may finish in any order, so only what the provider did and what Want, State and Rows assert counts.
	chance bool
}

type mask struct {
	shape *regexp.Regexp
	to    string
}

// Mask hides text that differs between two runs by nature, such as a digest over an id the database made up.
func (r *R) Mask(shape, to string) { r.masks = append(r.masks, mask{regexp.MustCompile(shape), to}) }

func (r *R) hide(s string) string {
	s = orderRef.ReplaceAllString(s, "$1-<attempt>")
	for _, m := range r.masks {
		s = m.shape.ReplaceAllString(s, m.to)
	}
	return s
}

// Count states how many rows a query must find.
func (r *R) Count(what string, want int, from string) {
	if got := r.Value("SELECT count(*)::text FROM " + from); got != fmt.Sprint(want) {
		r.fail("%s %s, want %d", got, what, want)
	}
}

type entry struct {
	label, text string
	set         []string // answers whose order is chance
}

// Response is an HTTP answer.
type Response struct {
	Status int
	Body   string
	JSON   map[string]any
}

func (r *R) fail(format string, args ...any) {
	if r.Err == nil {
		r.Err = fmt.Errorf(format, args...)
	}
}

func (r *R) SQL(sql string) {
	if err := r.arm.Owner.Exec(sql); err != nil {
		r.fail("%v in %s", err, sql)
	}
}

// Value is the first column of the first row, or "".
func (r *R) Value(sql string) string {
	rows, err := r.arm.Owner.Texts(sql)
	if err != nil {
		r.fail("%v in %s", err, sql)
	}
	if len(rows) == 0 {
		return ""
	}
	return rows[0]
}

func (r *R) Fake() *Fake { return r.arm.Fake }

func (r *R) engine() *Engine { return r.arm.Engines[(r.turn+r.arm.First)%len(r.arm.Engines)] }

var compared = []string{"Content-Type", "Cache-Control", "Vary", "Retry-After", "X-Request-Id", "Etag", "Set-Cookie", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials",
	"Access-Control-Expose-Headers", "Cache-Tag", "Expires"}

type Header map[string]string

func (r *R) send(ctx context.Context, method, path, body string, h Header) (Response, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d%s", r.engine().Port, path), strings.NewReader(body))
	if err != nil {
		return Response{}, "", err
	}
	req.Close = true // a kept connection can be one the server is closing, as it does after a body that is too large
	req.Header.Set("X-Request-Id", "req-1")
	req.Header.Set("X-Store-Slug", r.Slug)
	req.Header.Set("X-Real-Ip", fmt.Sprintf("10.0.%d.%d", r.N/250, r.N%250+1))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range h {
		if v == "-" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	do := http.DefaultClient.Do
	if len(body) > 256<<10 {
		do = headersOnly
	}
	res, err := do(req)
	if err != nil {
		return Response{}, "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return Response{}, "", err
	}
	out := Response{Status: res.StatusCode, Body: string(b)}
	_ = json.Unmarshal(b, &out.JSON)
	var heads []string
	for _, k := range compared {
		if v := res.Header.Values(k); len(v) > 0 {
			heads = append(heads, k+": "+strings.Join(v, ", "))
		}
	}
	if out.JSON["settlement"] != nil {
		// An edit's settlement is an open object. The TypeScript engine writes its keys as they were set, and as Postgres
		// stores them on a replay; package orderedit sorts them. Only this object's order is not compared.
		b = []byte(text(out.JSON))
	}
	return out, fmt.Sprintf("%d\n%s\n%s", res.StatusCode, strings.Join(heads, "\n"), b), nil
}

// headersOnly announces the body and never sends it. Both engines refuse a body that is too large by its announced length
// and hang up, so a client that is still sending may or may not see the answer.
func headersOnly(req *http.Request) (*http.Response, error) {
	conn, err := net.DialTimeout("tcp", req.URL.Host, 10*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(60 * time.Second)); err != nil {
		return nil, err
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nConnection: close\r\n", req.Method, req.URL.RequestURI(), req.URL.Host, req.ContentLength)
	if err := req.Header.Write(&head); err != nil {
		return nil, err
	}
	head.WriteString("\r\n")
	if _, err := conn.Write(head.Bytes()); err != nil {
		return nil, err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(res.Body)
	res.Body = io.NopCloser(bytes.NewReader(b))
	return res, err
}

// Do sends one request and records the answer.
func (r *R) Do(label, method, path, body string, h Header) Response {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, seen, err := r.send(ctx, method, path, body, h)
	if err != nil {
		r.fail("%s: %v", label, err)
	}
	r.log = append(r.log, entry{label: label, text: seen})
	r.turn++
	r.Last = out
	return out
}

const receipt = "receipt-token-of-the-order"

func (r *R) shop(label, path, body string, h Header) Response {
	all := Header{"X-Receipt-Token": receipt}
	for k, v := range h {
		all[k] = v
	}
	return r.Do(label, "POST", "/v1/shop/orders/"+r.Code+path, body, all)
}

// Charge starts an NMI payment.
func (r *R) Charge(key string) Response {
	return r.shop("charge "+key, "/gateway-payment", `{"method":"nmi","token":"tok-1","card":{"brand":"Visa","last4":"1111"}}`, Header{"Idempotency-Key": key})
}

// Intent mints a Stripe intent and returns its id.
func (r *R) Intent() string {
	id, _ := r.shop("payment-intent", "/payment-intent", "", nil).JSON["intentId"].(string)
	return id
}

func (r *R) Confirm(id string) { r.Fake().With(id, func(p *Intent) { p.Status = "succeeded" }) }

func (r *R) Pay(id string, h Header) Response {
	return r.shop("pay", "/pay", text(map[string]any{"method": "stripe", "token": map[string]string{"paymentIntentId": id}}), h)
}

func (r *R) Refresh() Response { return r.shop("refresh", "/payment/refresh", "", nil) }

func (r *R) Admin(label, method, path, body string) Response {
	return r.Do(label, method, "/v1/admin"+path, body, Header{"Authorization": "Bearer " + adminToken})
}

func (r *R) Refund(key string, more string) Response {
	r.orderLines()
	return r.Admin("refund "+key, "POST", "/orders/"+r.Code+"/refund", `{"idempotencyKey":"`+key+`"`+more+`}`)
}

// orderLines puts the order lines on disk in the order of their ids. Both engines read them for a refund without ORDER BY,
// so what they write follows the table's layout, which other sessions influence.
func (r *R) orderLines() {
	r.SQL("CLUSTER order_line USING order_line_pkey")
}

// Attempt is the newest attempt of an operation.
func (r *R) Attempt(operation string) string {
	return r.Value("SELECT id::text FROM payment_attempt WHERE store_id = '" + r.Store + "' AND operation = '" + operation + "' ORDER BY created_at DESC LIMIT 1")
}

func (r *R) AdminVerify(operation string) Response {
	return r.Admin("verify "+operation, "POST", "/payment-reconciliation/"+r.Attempt(operation)+"/verify", "{}")
}

func (r *R) ShopVerify() Response {
	return r.shop("shop verify", "/gateway-payment/"+r.Attempt("charge")+"/verify", "", nil)
}

func sign(secret, stamp, body string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(stamp + "." + body))
	return hex.EncodeToString(h.Sum(nil))
}

// Hook delivers a Stripe event. object is data.object as JSON.
func (r *R) Hook(eventID, kind, object string) Response {
	return r.HookSigned(eventID, kind, object, webhookSecret, time.Now())
}

func (r *R) HookSigned(eventID, kind, object, secret string, at time.Time) Response {
	body := `{"id":"` + eventID + fmt.Sprintf("_%d", r.N) + `","object":"event","type":"` + kind + `","data":{"object":` + object + `}}`
	stamp := fmt.Sprint(at.Unix())
	return r.Do("webhook "+kind+" "+eventID, "POST", "/v1/webhooks/stripe", body, Header{"Stripe-Signature": "t=" + stamp + ",v1=" + sign(secret, stamp, body), "X-Store-Slug": "-"})
}

// IntentEvent is the intent as Stripe sends it in an event: the charge is an id there.
func (r *R) IntentEvent(id string) string {
	f := r.Fake()
	f.mu.Lock()
	defer f.mu.Unlock()
	pi := f.intents[id]
	if pi == nil {
		r.fail("no intent %q", id)
		return "{}"
	}
	var o map[string]any
	_ = json.Unmarshal([]byte(f.intentJSON(pi)), &o)
	if pi.Status == "succeeded" {
		o["latest_charge"] = "ch_" + pi.ID
	}
	return text(o)
}

func (r *R) RefundEvent(n int) string {
	x := r.Fake().Refund(n)
	if x == nil {
		r.fail("no provider refund %d", n)
		return "{}"
	}
	return text(refundJSON(x))
}

// Chargeback delivers an NMI batch.
func (r *R) Chargeback(eventID, transactionID, account, secret string, at time.Time) Response {
	body := `{"event_id":"` + eventID + `","event_type":"chargeback.batch.complete","event_body":{"chargebacks":[{"id":"` + transactionID + `","amount":"65.00","reason":"fraud"},{"id":"unknown-1","amount":12.5}]}}`
	stamp := fmt.Sprint(at.Unix())
	return r.Do("nmi webhook "+eventID, "POST", "/v1/webhooks/nmi/"+r.Store+"/"+account, body, Header{"Webhook-Signature": "t=" + stamp + ",s=" + sign(secret, stamp, body)})
}

// Job runs a background pass with the clock moved ahead.
func (r *R) Job(name string, ahead time.Duration) {
	u := fmt.Sprintf("http://127.0.0.1:%d/?job=%s&store=%s&now=%d", r.engine().Jobs, name, r.Store, time.Now().Add(ahead).UnixMilli())
	res, err := http.Get(u)
	if err != nil {
		r.fail("job %s: %v", name, err)
		return
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if strings.Contains(string(b), "remaining connection slots") {
		r.arm.jobRefusals++
	}
	var v map[string]any
	if json.Unmarshal(b, &v) == nil {
		b = []byte(text(v))
	}
	r.log = append(r.log, entry{label: "job " + name, text: fmt.Sprintf("%d %s", res.StatusCode, b)})
	r.turn++
}

// Together sends n copies of one request at once. The answers are recorded as a set: which copy wins is chance.
func (r *R) Together(label string, n int, method, path string, body func(int) string, h Header) {
	seen := make([]string, n)
	done := make(chan error, n)
	for i := range n {
		go func() {
			_, s, err := r.send(context.Background(), method, path, body(i), h)
			seen[i] = s
			done <- err
		}()
	}
	for range n {
		if err := <-done; err != nil {
			r.fail("%s: %v", label, err)
		}
	}
	r.log = append(r.log, entry{label: label, set: seen})
	r.turn++
}

// Crash runs request while the provider holds its call, kills the engine there, and starts it again.
func (r *R) Crash(match string, fault Fault, request func()) {
	e := r.engine()
	at, was := r.turn, len(r.log)
	r.Fake().Fail(match, fault, 1)
	failed := r.Err
	done := make(chan struct{})
	go func() { defer close(done); request() }()
	if !r.Fake().WaitHeld(30 * time.Second) {
		r.fail("crash: %s was never called", match)
	}
	e.Kill()
	<-done
	r.Fake().Release()
	r.Err = failed // the request died with the process, as it should
	r.log = append(r.log[:was], entry{label: "crash during " + match})
	r.turn = at + 1
	r.settleSessions()
	r.restart(e)
}

// restart starts a dead engine. The time it takes, which is long on a busy machine, is taken out of the transcript.
func (r *R) restart(e *Engine) {
	from := time.Now()
	if err := e.Start(r.arm.LogDir + "/" + e.Kind + "-" + r.arm.Name + ".log"); err != nil {
		r.fail("restart: %v", err)
	}
	r.pauses = append(r.pauses, pause{time.Now(), time.Since(from)})
}

// settleSessions waits until Postgres noticed that the dead process is gone.
func (r *R) settleSessions() {
	for range 100 {
		if r.Value("SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'") == "0" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// HangUp sends the request and closes the connection while the provider is working. The engine must finish on its own.
func (r *R) HangUp(label, match, path, body string, h Header, settled string) {
	r.Fake().Fail(match, HoldAfter, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	all := Header{"X-Receipt-Token": receipt}
	for k, v := range h {
		all[k] = v
	}
	go func() { defer close(done); _, _, _ = r.send(ctx, "POST", path, body, all) }()
	if !r.Fake().WaitHeld(30 * time.Second) {
		r.fail("%s: provider was never called", label)
	}
	cancel()
	<-done
	time.Sleep(100 * time.Millisecond)
	r.Fake().Release()
	for range 200 {
		if r.Value(settled) == "t" || r.Value(settled) == "true" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.log = append(r.log, entry{label: label, text: "hung up"})
	r.turn++
}

// CutDatabase runs request, and while the provider holds its call makes sure that recording the answer loses its database
// connection.
func (r *R) CutDatabase(label, match string, lock, unlock func(), request func()) {
	e, at, was, failed := r.engine(), r.turn, len(r.log), r.Err
	r.Fake().Fail(match, HoldAfter, 1)
	done := make(chan struct{})
	go func() { defer close(done); request() }()
	if !r.Fake().WaitHeld(30 * time.Second) {
		r.fail("%s: provider was never called", label)
	}
	lock()
	r.Fake().Release()
	cut := false
	for range 200 {
		r.SQL("SELECT pg_stat_clear_snapshot()") // the view is frozen inside the lock's transaction otherwise
		if r.Value(`SELECT count(pg_terminate_backend(pid))::text FROM pg_stat_activity WHERE datname = current_database() AND usename = 'sellright_app' AND wait_event_type = 'Lock'`) != "0" {
			cut = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !cut {
		failed = fmt.Errorf("%s: nobody waited for the order", label)
	}
	unlock()
	<-done
	// How the request itself is answered depends on where the connection was lost. Both engines are restarted, and what
	// counts is what they find afterwards.
	r.Err = failed
	r.log = append(r.log[:was], entry{label: label, text: "database connection lost"})
	r.turn = at + 1
	e.Kill()
	r.settleSessions()
	r.restart(e)
}

// Want states what the provider must have done by now, whatever the engines agree on.
func (r *R) Want(charges, refunds int) {
	c, f := 0, 0
	for _, e := range r.Fake().Effects() {
		if strings.HasPrefix(e, "charge") {
			c++
		} else {
			f++
		}
	}
	if c != charges || f != refunds {
		r.fail("the provider made %d charges and %d refunds, want %d and %d: %v", c, f, charges, refunds, r.Fake().Effects())
	}
}

// State states what the order must be.
func (r *R) State(want string) {
	if got := r.Value("SELECT state::text FROM \"order\" WHERE store_id = '" + r.Store + "' AND code = '" + r.Code + "'"); got != want {
		r.fail("order is %s, want %s", got, want)
	}
}

// Transcript is everything one run left, normalised, in a form two runs can be compared by.
type Transcript struct {
	Name    string              `json:"name"`
	Steps   []string            `json:"steps"`
	Calls   []string            `json:"calls"`
	Effects []string            `json:"effects"`
	Rows    map[string][]string `json:"rows"`
}

var orderRef = regexp.MustCompile(`(PAY-\d+)-[0-9a-f]{8}\b`)

func (r *R) finish(name string) (*Transcript, error) {
	if r.Err != nil {
		var seen strings.Builder
		for _, e := range r.log {
			_, body, _ := strings.Cut(e.text, "\n{")
			fmt.Fprintf(&seen, "\n  %s: %.3s {%.400s", e.label, e.text, body)
		}
		return nil, fmt.Errorf("%w%s", r.Err, seen.String())
	}
	tables, err := r.arm.Owner.Texts(`SELECT c.table_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	rows := map[string][]any{}
	for _, table := range tables {
		if table == "store_secret" || r.chance { // sealed anew for every run
			continue
		}
		list, err := r.arm.Owner.Texts(`SELECT to_jsonb(x)::text FROM "` + table + `" x WHERE store_id = '` + r.Store + `'`)
		if err != nil {
			return nil, err
		}
		for _, s := range list {
			v := plain(json.RawMessage(r.hide(s)))
			rows[table] = append(rows[table], v)
		}
	}
	n := normalizer(rows, r.start, r.pauses)
	t := &Transcript{Name: name, Rows: n.rows, Steps: []string{}, Calls: []string{}, Effects: []string{}}
	clean := func(s string) string { return n.plainText(r.hide(s)) }
	sort := func(list []string) []string { // several requests ran at once
		if slices.ContainsFunc(r.log, func(e entry) bool { return e.set != nil }) {
			slices.Sort(list)
		}
		return list
	}
	for _, e := range r.log {
		if e.set != nil {
			for i := range e.set {
				e.set[i] = clean(e.set[i])
			}
			slices.Sort(e.set)
			e.text = strings.Join(e.set, "\n--\n")
		}
		t.Steps = append(t.Steps, clean(e.label+"\n"+e.text))
	}
	for _, c := range r.Fake().Calls() {
		if !r.chance {
			t.Calls = append(t.Calls, clean(c))
		}
	}
	sort(t.Calls)
	for _, c := range r.Fake().Effects() {
		t.Effects = append(t.Effects, clean(c))
	}
	sort(t.Effects)
	return t, nil
}

// Diff describes how b differs from a, or "".
func (a *Transcript) Diff(b *Transcript) string {
	var out bytes.Buffer
	lists := func(what string, x, y []string) {
		if slices.Equal(x, y) {
			return
		}
		for i := range max(len(x), len(y)) {
			at := func(l []string) string {
				if i < len(l) {
					return l[i]
				}
				return "(none)"
			}
			if at(x) != at(y) {
				p, q := excerpt(at(x), at(y))
				fmt.Fprintf(&out, "%s %d\n   want %s\n   got  %s\n", what, i, p, q)
			}
		}
	}
	lists("step", a.Steps, b.Steps)
	lists("provider call", a.Calls, b.Calls)
	lists("provider effect", a.Effects, b.Effects)
	for _, table := range union(a.Rows, b.Rows) {
		if !slices.Equal(a.Rows[table], b.Rows[table]) {
			gone, extra := only(a.Rows[table], b.Rows[table]), only(b.Rows[table], a.Rows[table])
			if len(gone) == 1 && len(extra) == 1 {
				gone[0], extra[0] = excerpt(gone[0], extra[0])
			}
			fmt.Fprintf(&out, "table %s\n   want %s\n   got  %s\n", table, strings.Join(gone, "\n        "), strings.Join(extra, "\n        "))
		}
	}
	return out.String()
}

func excerpt(a, b string) (string, string) {
	a, b = rowName.ReplaceAllString(a, ""), rowName.ReplaceAllString(b, "")
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	cut := func(s string) string { return s[max(0, min(len(s), at-160)):min(len(s), at+200)] }
	return cut(a), cut(b)
}
