package adminauth

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Logout is POST /v1/admin/logout. It checks the CSRF token itself: the route is open to a caller without a live session.
func (s *Service) Logout() adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		if !auth.CSRFValid(r) {
			return httpx.NewError(http.StatusForbidden, "CSRF_INVALID", "invalid CSRF token")
		}
		if token := auth.AdminToken(r); token != "" {
			if err := s.Auth.DeleteAdminSession(r.Context(), token); err != nil {
				return err
			}
		}
		auth.ClearAuthCookies(w)
		return httpx.WriteJSON(w, http.StatusOK, done())
	})
}

// Me is GET /v1/admin/me.
func (s *Service) Me() adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		a, _, err := s.Auth.RequireAdmin(r)
		if err != nil {
			return err
		}
		kind, via := "human", "session"
		if a.Kind == auth.KindAgent {
			kind = "agent"
		}
		if a.APIToken {
			via = "api_token"
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("email", a.Email), kv("isInstallationAdmin", a.IsInstallationAdmin), kv("kind", kind), kv("auth", via),
			kv("stores", storesOf(a)), kv("totpEnabled", a.TOTPEnabled), kv("passkeyEnabled", a.PasskeyEnabled), kv("passkeyReviewRequired", a.PasskeyReviewRequired),
			kv("totpEnrollmentRequired", auth.SecondFactorEnrollmentRequired(a))})
	})
}

// Capabilities is GET /v1/admin/capabilities: the same for every caller.
func (s *Service) Capabilities() adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, _ *http.Request) error {
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("passkeys", s.PasskeysEnabled)})
	})
}

var (
	hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	family   = regexp.MustCompile(`^[A-Za-z0-9 ,'"-]{1,160}$`)
	fontURL  = regexp.MustCompile(`^/[A-Za-z0-9/._-]{1,200}\.woff2$`)
	weight   = regexp.MustCompile(`^[0-9]{3}( [0-9]{3})?$`)
	// logoStart and logoRest are /^(https:\/\/|\/)[^\s"'()<>]{1,500}$/: the length is counted in UTF-16 units, so it is checked apart.
	logoRest = regexp.MustCompile(`^[^\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}"'()<>]+$`)
)

func neutralBranding() obj {
	return obj{kv("storeName", nil), kv("logoUrl", nil), kv("theme", nil), kv("fontFaces", []obj{})}
}

// published is isStorePublished: only an explicit false hides a store.
func published(config any) bool {
	v := adminreq.At(config, "published")
	b, isBool := v.(bool)
	return !(isBool && !b)
}

func text(v any) (string, bool) { s, ok := v.(string); return s, ok }

// Branding is GET /v1/admin/branding: what the sign-in screens show of the store of this host. Only display facts, every one
// validated so a bad config cannot inject style. An unknown host, an unpublished store or a malformed value is the neutral
// answer.
func (s *Service) Branding() adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		out := neutralBranding()
		if st, err := s.StoreFor(r); err == nil && st != nil {
			if cfg, err := reqin.Decode(st.Config); err == nil {
				out = brandingOf(st.Name, cfg)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		return httpx.WriteJSON(w, http.StatusOK, out)
	})
}

func brandingOf(name string, config any) obj {
	if !published(config) {
		return neutralBranding()
	}
	identity := adminreq.At(config, "identity")
	if _, isObject := identity.(*reqin.Object); !isObject {
		identity = nil
	}
	str := func(key, fallback string) string {
		if v, ok := text(adminreq.At(identity, key)); ok && jsnum.Trim(v) != "" {
			return jsnum.Trim(v)
		}
		return fallback
	}
	storeName := str("storeName", func() string {
		if name != "" {
			return name
		}
		return "Storefront Demo"
	}())
	colorOf := func(key, fallback string) string {
		if v, ok := text(adminreq.At(identity, "colors", key)); ok {
			return v
		}
		return fallback
	}
	primary, background, surface := colorOf("primary", "#18181b"), colorOf("background", "#ffffff"), colorOf("surface", "#f4f4f5")
	ink, muted, border := colorOf("text", "#18181b"), colorOf("textMuted", "#71717a"), colorOf("border", "#e4e4e7")
	_, primarySet := text(adminreq.At(identity, "colors", "primary"))
	_, colorsObject := adminreq.At(identity, "colors").(*reqin.Object)
	allHex := true
	for _, c := range []string{primary, background, surface, ink, muted, border} {
		allHex = allHex && hexColor.MatchString(c)
	}
	logo := any(nil)
	if u := str("logoImageUrl", ""); u != "" {
		rest := ""
		switch {
		case strings.HasPrefix(u, "https://"):
			rest = u[len("https://"):]
		case strings.HasPrefix(u, "/"):
			rest = u[1:]
		}
		if n := jsnum.Len(rest); n >= 1 && n <= 500 && logoRest.MatchString(rest) {
			logo = u
		}
	}
	familyOf := func(key string) any {
		if v, ok := text(adminreq.At(identity, "fonts", key)); ok && family.MatchString(v) {
			return v
		}
		return nil
	}
	var theme any
	if colorsObject && primarySet && allHex {
		theme = obj{kv("primary", primary), kv("background", background), kv("surface", surface), kv("text", ink), kv("textMuted", muted), kv("border", border),
			kv("fontDisplay", familyOf("display")), kv("fontBody", familyOf("body")), kv("fontLogo", familyOf("logo"))}
	}
	faces := []obj{}
	if list, ok := adminreq.At(identity, "fontFaces").([]any); ok {
		for _, f := range list {
			fam, okFamily := text(adminreq.At(f, "family"))
			u, okURL := text(adminreq.At(f, "url"))
			if !(okFamily && family.MatchString(fam) && okURL && fontURL.MatchString(u) && !strings.Contains(u, "..")) {
				continue
			}
			wt := "400"
			if v, ok := text(adminreq.At(f, "weight")); ok && weight.MatchString(v) {
				wt = v
			}
			style := "normal"
			if v, _ := text(adminreq.At(f, "style")); v == "italic" {
				style = "italic"
			}
			if len(faces) < 12 {
				faces = append(faces, obj{kv("family", fam), kv("url", u), kv("weight", wt), kv("style", style)})
			}
		}
	}
	return obj{kv("storeName", storeName), kv("logoUrl", logo), kv("theme", theme), kv("fontFaces", faces)}
}
