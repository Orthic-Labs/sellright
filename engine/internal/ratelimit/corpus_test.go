package ratelimit

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type corpusRow struct {
	Kind string          `json:"kind"`
	In   json.RawMessage `json:"in"`
	Out  json.RawMessage `json:"out"`
}

// scripted answers the limiter from a list and records every call it makes.
type scripted struct {
	answers []int
	calls   [][]any
}

func (s *scripted) next(call ...any) (int, error) {
	s.calls = append(s.calls, call)
	if len(s.answers) == 0 {
		return 0, nil
	}
	a := s.answers[0]
	s.answers = s.answers[1:]
	return a, nil
}

func (s *scripted) Check(_ context.Context, b, k string, w time.Duration, n int) (int, error) {
	return s.next("check", b, k, w.Milliseconds(), n)
}
func (s *scripted) Consume(_ context.Context, b, k string, w time.Duration, n int) (int, error) {
	return s.next("consume", b, k, w.Milliseconds(), n)
}
func (s *scripted) RecordFailure(_ context.Context, b, k string, w time.Duration) error {
	s.calls = append(s.calls, []any{"record", b, k, w.Milliseconds()})
	return nil
}
func (s *scripted) Clear(_ context.Context, b, k string) error {
	s.calls = append(s.calls, []any{"clear", b, k})
	return nil
}

func callLimiter(ctx context.Context, l *Limiter, fn, ip, id string) (int, error) {
	none := func(err error) (int, error) { return 0, err }
	switch fn {
	case "attemptRetryAfter":
		return l.AttemptRetryAfter(ctx, ip, id)
	case "checkoutIpRetryAfter":
		return l.CheckoutIPRetryAfter(ctx, ip, id)
	case "loginRetryAfter":
		return l.LoginRetryAfter(ctx, ip, id)
	case "recordLoginFailure":
		return none(l.RecordLoginFailure(ctx, ip, id))
	case "clearLoginAttempts":
		return none(l.ClearLoginAttempts(ctx, ip, id))
	case "customerAuthIpRetryAfter":
		return l.CustomerAuthIPRetryAfter(ctx, ip)
	case "recordCustomerAuthIpFailure":
		return none(l.RecordCustomerAuthIPFailure(ctx, ip))
	case "giftCardLookupRetryAfter":
		return l.GiftCardLookupRetryAfter(ctx, ip, id)
	case "recordGiftCardMiss":
		return none(l.RecordGiftCardMiss(ctx, ip, id))
	case "webhookSignatureRetryAfter":
		return l.WebhookSignatureRetryAfter(ctx, id, ip)
	case "recordWebhookSignatureFailure":
		return none(l.RecordWebhookSignatureFailure(ctx, id, ip))
	case "checkEmailRetryAfter":
		return l.CheckEmailRetryAfter(ctx, ip)
	case "reserveAdminAuthAttempt":
		return l.ReserveAdminAuthAttempt(ctx, ip, id)
	case "reserveAdminSecondStepAttempt":
		return l.ReserveAdminSecondStepAttempt(ctx, ip, id)
	case "reserveAdminResetTokenUse":
		return l.ReserveAdminResetTokenUse(ctx, ip)
	case "reserveAdminResetRequest":
		return l.ReserveAdminResetRequest(ctx, ip, id)
	case "clearAdminAuthFailures":
		return none(l.ClearAdminAuthFailures(ctx, ip, id))
	case "reserveHubSessionCreate":
		return l.HubSessionRetryAfter(ctx, ip)
	}
	panic("unknown function " + fn)
}

func TestMatchesTypeScriptCorpus(t *testing.T) {
	cfg, err := ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	dir := os.Getenv("ENGINE_AUTH_CORPUS")
	if dir == "" {
		dir = "testdata"
	}
	f, err := os.Open(filepath.Join(dir, "ratelimit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	n, bad := map[string]int{}, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		n[r.Kind]++
		b, _ := json.Marshal(run(t, cfg, r))
		var got, want any
		_ = json.Unmarshal(b, &got)
		_ = json.Unmarshal(r.Out, &want)
		if !reflect.DeepEqual(got, want) {
			if bad++; bad <= 8 {
				t.Errorf("%s: got %s, want %s\n in: %.500s", r.Kind, b, r.Out, r.In)
			}
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ip", "cidr", "clientip", "limiter", "window"} {
		if n[k] == 0 {
			t.Errorf("the corpus holds no %s row", k)
		}
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func in[T any](t *testing.T, r corpusRow) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.In, &v); err != nil {
		t.Fatalf("%s: %v: %s", r.Kind, err, r.In)
	}
	return v
}

func run(t *testing.T, cfg Config, r corpusRow) any {
	switch r.Kind {
	case "ip":
		a := in[string](t, r)
		return map[string]any{"key": IPKey(a), "local": isLocalProxy(a)}
	case "cidr":
		v := in[struct {
			A    string
			List []string
		}](t, r)
		return inCIDRs(v.A, v.List)
	case "clientip":
		v := in[struct {
			H              [][2]string
			CF             bool
			Header, Remote string
			Proxies        []string
		}](t, r)
		h := http.Header{}
		for _, p := range v.H {
			h.Add(p[0], p[1])
		}
		q := &http.Request{Header: h}
		if v.Remote != "" {
			q.RemoteAddr = "[" + v.Remote + "]:1"
		}
		return Config{BehindCloudflare: v.CF, TrustedHeader: v.Header, TrustedProxies: v.Proxies}.ClientIP(q)
	case "limiter":
		v := in[struct {
			Fn, IP, ID string
			Answers    []int
		}](t, r)
		b := &scripted{answers: v.Answers}
		got, err := callLimiter(t.Context(), NewWithBackend(cfg, b), v.Fn, v.IP, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"r": got, "calls": b.calls}
	case "window":
		v := in[struct {
			Fast   bool
			Limit  int
			W, Now int64
			Ops    [][3]any
		}](t, r)
		now := v.Now
		clock := func() time.Time { return time.UnixMilli(now) }
		mem := NewMemory()
		mem.now = clock
		var b Backend = mem
		if v.Fast {
			fd := NewFastDeny(mem)
			fd.now = clock
			b = fd
		}
		window, out := time.Duration(v.W)*time.Millisecond, []int{}
		for _, op := range v.Ops {
			now += int64(op[1].(float64))
			key, retry := op[2].(string), 0
			var err error
			switch op[0] {
			case "consume":
				retry, err = b.Consume(t.Context(), "b", key, window, v.Limit)
			case "check":
				retry, err = b.Check(t.Context(), "b", key, window, v.Limit)
			case "record":
				err = b.RecordFailure(t.Context(), "b", key, window)
			case "clear":
				err = b.Clear(t.Context(), "b", key)
			}
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, retry)
		}
		return out
	}
	t.Fatalf("unknown kind %s", r.Kind)
	return nil
}
