package container

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// service is the text of one service of the example, up to the next one or the comment before it.
func service(t *testing.T, name string) string {
	t.Helper()
	_, rest, found := strings.Cut(string(compose), "\n  "+name+":\n")
	if !found {
		t.Fatalf("no service %s", name)
	}
	if end := regexp.MustCompile(`(?m)^(  [a-z#]|[a-z])`).FindStringIndex(rest); end != nil {
		rest = rest[:end[0]]
	}
	return rest
}

func TestCaddyIsOptIn(t *testing.T) {
	if !strings.Contains(service(t, "caddy"), "\n    profiles: [caddy]\n") {
		t.Error("caddy runs without being asked for")
	}
	for _, name := range []string{"postgres", "prepare", "sellright", "storefront"} {
		if s := service(t, name); strings.Contains(s, "caddy") || strings.Contains(s, "network_mode") {
			t.Errorf("%s depends on the Caddy profile", name)
		}
	}
	// Whatever is published stays on the machine; only Caddy, on the host's network, is reachable from outside.
	for _, published := range regexp.MustCompile(`(?m)^\s+ports: (.*)$`).FindAllStringSubmatch(string(compose), -1) {
		if !regexp.MustCompile(`^\['127\.0\.0\.1:\d+:\d+'\]$`).MatchString(published[1]) {
			t.Errorf("published to the outside: %s", published[1])
		}
	}
	if strings.Contains(service(t, "postgres"), "ports:") {
		t.Error("the database has a port")
	}
}

// caddyfile runs the caddy service's script as Compose would hand it over, up to starting Caddy.
func caddyfile(t *testing.T, admin, shops string, authority ...string) (string, error) {
	t.Helper()
	_, script, found := strings.Cut(service(t, "caddy"), "\n      - |\n")
	script, _, ends := strings.Cut(script, "\n        exec caddy run --config /tmp/Caddyfile --adapter caddyfile\n")
	if !found || !ends {
		t.Fatal("the caddy service has no script")
	}
	out := filepath.Join(t.TempDir(), "Caddyfile")
	script = regexp.MustCompile(`(?m)^        `).ReplaceAllString(script, "")
	script = strings.NewReplacer("$$", "$", "/tmp/Caddyfile", out).Replace(script)
	run := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	run.Env = []string{"PATH=/usr/bin:/bin", "ADMIN_HOST=" + admin, "SHOP_HOSTS=" + shops, "ACME_DIRECTORY=" + strings.Join(authority, "")}
	if said, err := run.CombinedOutput(); err != nil {
		if _, written := os.Stat(out); written == nil {
			t.Fatalf("refused, but wrote a file: %s", said)
		}
		return string(said), err
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), nil
}

func TestCaddyfile(t *testing.T) {
	text, err := caddyfile(t, "Admin.shop.io", "shop.io,www.shop.io,shop.io")
	if err != nil {
		t.Fatal(text, err)
	}
	for _, want := range []string{
		"\nadmin.shop.io, shop.io, www.shop.io {\n",
		"header_up X-Real-IP {remote_host}\n",
		"header_up -CF-Connecting-IP\n",
		"\nhttp://, https:// {\n\trespond \"No such site.\" 421\n}\n",
		"reverse_proxy 127.0.0.1:3300 {\n",
		"header ?Strict-Transport-Security \"max-age=31536000\"\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	// X-Forwarded-For, -Host and -Proto are Caddy's own unless it is told to trust a proxy before it.
	if strings.Contains(text, "trusted_proxies") {
		t.Error("what a visitor claims must not be trusted")
	}
	if program, err := exec.LookPath("caddy"); err == nil {
		file := filepath.Join(t.TempDir(), "Caddyfile")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if said, err := exec.CommandContext(t.Context(), program, "validate", "--config", file, "--adapter", "caddyfile").CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", said, err)
		}
	}
	if strings.Contains(text, "acme_ca") {
		t.Error("a certificate authority nobody asked for")
	}
	const staging = "https://acme-staging-v02.api.letsencrypt.org/directory"
	if text, err := caddyfile(t, "admin.shop.io", "", staging); err != nil || !strings.Contains(text, "\tacme_ca "+staging+"\n") {
		t.Error(text, err)
	}
	if text, err := caddyfile(t, "admin.shop.io", ""); err != nil || !strings.Contains(text, "\nadmin.shop.io {\n") {
		t.Fatal(text, err)
	}
}

func TestCaddyRefusesBadNames(t *testing.T) {
	for _, bad := range []string{"http://ca.example/dir", "https://", "https://ca.example/dir }", "https://ca.example/dir\nimport x", "{env.HOME}"} {
		if text, err := caddyfile(t, "admin.shop.io", "", bad); err == nil {
			t.Errorf("certificate authority %q accepted:\n%s", bad, text)
		}
	}
	for _, bad := range []string{"", "localhost", "203.0.113.5", "https://shop.io", "shop.io/path", "shop.io:443", "*.shop.io", "-a.shop.io", "shop.io {", "shop.io\nimport x", "{env.HOME}"} {
		if text, err := caddyfile(t, bad, ""); err == nil {
			t.Errorf("admin %q accepted:\n%s", bad, text)
		}
		if bad == "" {
			continue // no storefront
		}
		if text, err := caddyfile(t, "admin.shop.io", bad); err == nil {
			t.Errorf("storefront %q accepted:\n%s", bad, text)
		}
	}
}
