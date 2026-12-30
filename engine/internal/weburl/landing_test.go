package weburl

import (
	"strings"
	"testing"
)

func TestLanding(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", 2048-len("https://example.com/"))
	for _, ok := range []string{"https://example.com", "https://example.com/welcome?from=sign-in&a=%20", "https://app.example.com:8443/x/", long} {
		if got, valid := Landing(ok); !valid || got != ok {
			t.Errorf("Landing(%q) = %q, %v; want it kept as written", ok, got, valid)
		}
	}
	for _, bad := range []string{"", "http://example.com", "http://localhost/x", "//example.com", "/account", "javascript:alert(1)", "https://", "https:example.com",
		"https://user@example.com", "https://user:pass@example.com", "https://@example.com", "https://example.com/#top", "https://example.com/#",
		`https://example.com\@evil.example`, "https://exa mple.com", "https://example.com/a b", "https://example.com/\n", "https://exa<mple.com", long + "a"} {
		if got, valid := Landing(bad); valid {
			t.Errorf("Landing(%q) = %q; want it refused", bad, got)
		}
	}
}
