package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var leading = regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]+?)(?:_FILE)?:`)

func from(env map[string]string) (Config, error) {
	return FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
}

// Every environment of testdata/env.jsonl was parsed by env.ts (scripts/oracle/env.vec.ts). The same settings must be refused.
func TestRefusesWhatTypeScriptRefuses(t *testing.T) {
	f, err := os.Open("testdata/env.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	lines, rows, bad := bufio.NewScanner(f), 0, 0
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var row struct {
			Names []string
			Env   map[string]string
			Bad   []string
		}
		if err := json.Unmarshal(lines.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.Names != nil {
			var have []string
			for _, s := range Settings() {
				have = append(have, s.Name)
			}
			slices.Sort(have)
			slices.Sort(row.Names)
			if !slices.Equal(have, row.Names) {
				t.Errorf("the schema differs\n got: %q\nwant: %q", have, row.Names)
			}
			continue
		}
		rows++
		env := map[string]string{"DATABASE_URL": "postgres://u@127.0.0.1/shop"}
		for k, v := range row.Env {
			env[k] = v
		}
		_, err := from(env)
		got := []string{}
		if err != nil {
			for _, m := range leading.FindAllStringSubmatch(err.Error(), -1) {
				got = append(got, m[1])
			}
		}
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, row.Bad) {
			if bad++; bad < 15 {
				t.Errorf("%q\n got: %q\nwant: %q", row.Env, got, row.Bad)
			}
		}
	}
	t.Logf("%d environments, %d mismatches", rows, bad)
}

func TestErrorsNeverShowAValue(t *testing.T) {
	secret := "sk_live_do_not_show"
	for _, s := range Settings() {
		if _, err := from(map[string]string{"DATABASE_URL": "postgres://u@127.0.0.1/shop", s.Name: secret}); err != nil && (strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), s.Name)) {
			t.Errorf("%s: %v", s.Name, err)
		}
	}
	if _, err := from(nil); err == nil || !strings.Contains(err.Error(), "DATABASE_URL: required") {
		t.Errorf("a missing database: %v", err)
	}
}

func TestMountedFiles(t *testing.T) {
	read := func(path string) ([]byte, error) {
		if path == "/run/secrets/key" {
			return []byte(" two\nlines \r\n\n"), nil
		}
		return nil, fs.ErrNotExist
	}
	env := map[string]string{"COOKIE_SECRET_FILE": "/run/secrets/key", "SMTP_PASS": "direct", "SMTP_PASS_FILE": "/run/secrets/key", "DOWNLOAD_URL_SECRET_FILE": "/gone", "HOST_FILE": "/run/secrets/key"}
	get, errs := environment(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, read)
	for name, want := range map[string]string{"COOKIE_SECRET": " two\nlines ", "SMTP_PASS": "direct", "HOST": ""} {
		if v, _ := get(name); v != want {
			t.Errorf("%s: %q, want %q", name, v, want)
		}
	}
	if err := errors.Join(errs...); err == nil || err.Error() != "DOWNLOAD_URL_SECRET_FILE: the file cannot be read" {
		t.Errorf("an unreadable file: %v", err)
	}
}

// A worker takes a second advisory lock while it holds one, so it must never be given a single connection for them.
func TestAdvisoryConnections(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want int
	}{{map[string]string{"PGPOOL_MAX": "3"}, 1}, {map[string]string{"PGPOOL_MAX": "3", "JOBS_ENABLED": "1"}, 2}, {map[string]string{"PGADVISORY_POOL_MAX": "1", "JOBS_ENABLED": "1"}, 2},
		{map[string]string{"PGPOOL_MAX": "12", "JOBS_ENABLED": "1"}, 3}, {map[string]string{"PGPOOL_MAX": "40"}, 4}, {map[string]string{"PGADVISORY_POOL_MAX": "9"}, 9}} {
		c.env["NODE_ENV"], c.env["DATABASE_URL"] = "test", "postgres://x@127.0.0.1:1/x_test"
		cfg, err := from(c.env)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.AdvisoryMax(); got != c.want {
			t.Errorf("%v: %d, want %d", c.env, got, c.want)
		}
	}
}
