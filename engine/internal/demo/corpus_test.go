package demo

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/policy.json holds what the original interactive-policy.mjs answered (scripts/oracle/demo-policy.mjs).
type corpus struct {
	Rows []struct {
		Path, Method, Body string
		Request, Login     bool
		BodyOK             int
	}
	Heads []struct {
		Headers             map[string]string
		Host, Method, Path  string
		Same, Native, Probe bool
		Target              string
	}
}

func loadCorpus(t *testing.T, path string) (c corpus) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Rows) < 1000 || len(c.Heads) < 100 {
		t.Fatalf("corpus is too small: %d, %d", len(c.Rows), len(c.Heads))
	}
	return c
}

func TestPolicyAnswersAsTheOriginal(t *testing.T) {
	path := os.Getenv("DEMO_CORPUS") // a larger or differently seeded run
	if path == "" {
		path = "testdata/policy.json"
	}
	c, bad := loadCorpus(t, path), 0
	report := func(format string, args ...any) {
		if bad++; bad <= 20 {
			t.Errorf(format, args...)
		}
	}
	for _, r := range c.Rows {
		body, err := parseJSON([]byte(r.Body))
		if err != nil {
			t.Fatalf("%s: %v", r.Body, err)
		}
		if got := interactiveRequest(r.Method, r.Path); got != r.Request {
			report("request %s %s = %t", r.Method, r.Path, got)
		}
		// -1: the original threw, which refuses too.
		if got := interactiveBody(r.Path, body); got != (r.BodyOK == 1) {
			report("body %s %s = %t", r.Path, r.Body, got)
		}
		if got := demoAdminCredentials(body); got != r.Login {
			report("login %s = %t", r.Body, got)
		}
	}
	for _, r := range c.Heads {
		h := func(name string) (string, bool) { v, ok := r.Headers[name]; return v, ok }
		if got := sameOriginMutation(h, r.Host); got != r.Same {
			report("same origin %v %s = %t", r.Headers, r.Host, got)
		}
		if got := nativeDemoLogin(h, r.Path, r.Method); got != r.Native {
			report("native %v = %t", r.Headers, got)
		}
		if got := probeRequest(r.Method, h); got != r.Probe {
			report("probe %v = %t", r.Headers, got)
		}
		if got := demoRouteTarget(r.Path); got != r.Target {
			report("target %s = %s", r.Path, got)
		}
	}
	if bad > 0 {
		t.Errorf("%d answers differ", bad)
	}
}
