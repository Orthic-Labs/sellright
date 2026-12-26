// Package mail renders the messages about a shopper's own account, sign-in, contact form and waiting lists.
//
// mail.go and text.go are a private copy of internal/effects, whose layout helpers are not exported; delete the copy when
// they are.
package mail

import (
	"cmp"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/mailtext"
)

type Message = effects.Message

type colors struct{ text, muted, footer, rule, button, buttonText, surface, background, card, accent string }

type theme struct {
	font, headingFont string
	colors            colors
	logoURL, footer   string // "" = none
}

func defaultTheme() theme {
	const font = "-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif"
	return theme{font: font, headingFont: font, colors: colors{text: "#1d1f23", muted: "#5f636b", footer: "#6b6f77", rule: "#e6e6e9", button: "#1d1f23",
		buttonText: "#ffffff", surface: "#f5f5f7", background: "#efeff2", card: "#ffffff", accent: "#1d1f23"}}
}

var (
	hexColor = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	fontList = regexp.MustCompile(`^[A-Za-z0-9 ,'-]{1,200}$`)
)

// resolveTheme reads store.config.emailTheme. An invalid value keeps its default, so what staff type can never put
// markup or CSS into a customer's e-mail.
func resolveTheme(config json.RawMessage) theme {
	t := defaultTheme()
	raw, ok := object(config)["emailTheme"].(map[string]any)
	if !ok {
		return t
	}
	valid := func(v any, shape *regexp.Regexp, def string) string {
		if s, ok := v.(string); ok && shape.MatchString(jsnum.Trim(s)) {
			return jsnum.Trim(s)
		}
		return def
	}
	set, c := nested(raw, "colors"), &t.colors
	c.text, c.muted, c.footer = valid(set["text"], hexColor, c.text), valid(set["muted"], hexColor, c.muted), valid(set["footer"], hexColor, c.footer)
	c.rule, c.button = valid(set["rule"], hexColor, c.rule), valid(set["button"], hexColor, c.button)
	c.buttonText, c.surface = valid(set["buttonText"], hexColor, c.buttonText), valid(set["surface"], hexColor, c.surface)
	c.background, c.card = valid(set["background"], hexColor, c.background), valid(set["card"], hexColor, c.card)
	c.accent = valid(set["accent"], hexColor, c.button) // links follow the button unless set
	t.font = valid(raw["fontFamily"], fontList, t.font)
	t.headingFont = valid(raw["headingFont"], fontList, t.font)
	if s, _ := raw["footerText"].(string); jsnum.Len(jsnum.Trim(s)) <= 120 && !strings.ContainsAny(jsnum.Trim(s), "\r\n") {
		t.footer = jsnum.Trim(s)
	}
	if s, _ := raw["logoUrl"].(string); jsnum.Len(jsnum.Trim(s)) <= 2048 && !spaces.MatchString(jsnum.Trim(s)) && webURL(jsnum.Trim(s)) {
		t.logoURL = jsnum.Trim(s)
	}
	return t
}

// Sender is who a message comes from.
type Sender struct {
	Name, StorefrontURL, From string
	theme                     theme
}

func appPairs(raw string) [][2]string {
	var out [][2]string
	for _, entry := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out = append(out, [2]string{jsnum.Lower(jsnum.Trim(k)), jsnum.Trim(v)})
		}
	}
	return out
}

// AppValue reads an "app=value,..." setting. "" is no value.
func AppValue(raw, appKey string) (value string) {
	appKey = jsnum.Lower(jsnum.Trim(appKey))
	if appKey == "" {
		return ""
	}
	for _, p := range appPairs(raw) {
		if p[0] == appKey && p[1] != "" {
			value = p[1] // the last entry wins
		}
	}
	return value
}

func configText(config json.RawMessage, key string) string {
	s, _ := object(config)[key].(string)
	return jsnum.Trim(s)
}

// ForStore resolves the mail identity of a store: its own config, then the deployment default. A store's mail must not
// link to another store's shop.
func ForStore(cfg effects.Config, name string, config json.RawMessage) Sender {
	return Sender{Name: name, StorefrontURL: StorefrontURL(cfg, config), From: cmp.Or(configText(config, "emailFrom"), configText(config, "fromEmail"), cfg.SMTPFrom),
		theme: resolveTheme(config)}
}

// ForApp is the identity of the contact form, the waiting lists and the subscriptions: the app's environment override or
// the deployment default. The store's own sender, address and theme are not used there; that is the source's behaviour.
func ForApp(cfg effects.Config, name, appKey string) Sender {
	return Sender{Name: name, StorefrontURL: cmp.Or(AppValue(cfg.StorefrontBy, appKey), cfg.StorefrontURL), From: cmp.Or(AppValue(cfg.FromByApp, appKey), cfg.SMTPFrom),
		theme: defaultTheme()}
}

// StorefrontURL is the base of every link in a store's mail, without a trailing slash.
func StorefrontURL(cfg effects.Config, config json.RawMessage) string {
	u := strings.TrimRight(jsnum.Trim(cmp.Or(configText(config, "storefrontUrl"), cfg.StorefrontURL)), "/")
	if !webURL(u) {
		return cfg.StorefrontURL
	}
	return u
}

func subject(store, title string) string {
	return lineBreaks.ReplaceAllString("["+store+"] "+title, " ") // a line break here would inject a mail header
}

const table = `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"`

func (s Sender) button(url, label string) string {
	c := s.theme.colors
	return `<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin:24px 0"><tr><td style="border-radius:6px;background:` + c.button +
		`"><a href="` + escape(url) + `" style="display:inline-block;padding:13px 26px;font-size:15px;font-weight:600;line-height:1.2;color:` + c.buttonText +
		`;text-decoration:none;border-radius:6px">` + escape(label) + `</a></td></tr></table>`
}

func (s Sender) panel(inner string) string {
	return table + ` style="margin:20px 0"><tr><td style="background:` + s.theme.colors.surface + `;border-radius:8px;padding:18px 20px">` + inner + `</td></tr></table>`
}

// shell wraps a body. preheader is the inbox preview line; subjectText "" uses the title.
func (s Sender) shell(title, body, preheader, subjectText string) Message {
	t, c := s.theme, s.theme.colors
	footer := cmp.Or(t.footer, s.Name)
	logo, preview := "", ""
	if t.logoURL != "" {
		logo = `<img src="` + escape(t.logoURL) + `" alt="" width="56" height="56" style="display:block;margin:0 auto 10px;border:0;width:56px;height:56px">`
	}
	if preheader != "" {
		preview = `<div style="display:none;max-height:0;overflow:hidden;mso-hide:all;font-size:1px;line-height:1px;color:` + c.background + `;opacity:0">` +
			escape(preheader) + strings.Repeat("&#8204;&nbsp;", 40) + `</div>`
	}
	link := escape(s.StorefrontURL)
	return Message{
		Subject: subject(s.Name, cmp.Or(subjectText, title)),
		HTML: `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light"><meta name="supported-color-schemes" content="light"><title>` + escape(title) + `</title>
<style>
  body{margin:0;padding:0;background:` + c.background + `}
  p{margin:0 0 16px}
  a{color:` + c.accent + `}
  ul{margin:0 0 16px;padding-left:20px}
  li{margin:0 0 6px}
  @media (max-width:620px){
    .sr-card{padding:28px 20px !important}
    .sr-outer{padding:16px 8px !important}
    .sr-col{display:block !important;width:100% !important;padding:0 0 16px !important}
    .sr-h1{font-size:22px !important}
  }
</style></head>
<body style="margin:0;padding:0;background:` + c.background + `">
` + preview + table + ` style="background:` + c.background + `"><tr><td align="center" class="sr-outer" style="padding:32px 16px">
` + table + ` style="max-width:600px">
<tr><td align="center" style="padding:0 0 22px">` + logo + `<a href="` + link + `" style="font-family:` + t.headingFont + `;font-size:15px;font-weight:700;letter-spacing:3px;text-transform:uppercase;color:` + c.text + `;text-decoration:none">` + escape(s.Name) + `</a></td></tr>
<tr><td class="sr-card" style="background:` + c.card + `;border-radius:10px;padding:40px 40px 32px;font-family:` + t.font + `;font-size:15px;line-height:1.6;color:` + c.text + `">
<h1 class="sr-h1" style="margin:0 0 20px;font-family:` + t.headingFont + `;font-size:26px;line-height:1.25;font-weight:700;color:` + c.text + `">` + escape(title) + `</h1>
` + body + `
</td></tr>
<tr><td align="center" style="padding:24px 16px 8px;font-family:` + t.font + `;font-size:12px;line-height:1.6;color:` + c.footer + `">
<p style="margin:0 0 6px">Questions? Just reply to this email.</p>
<p style="margin:0">` + escape(footer) + ` · <a href="` + link + `" style="color:` + c.footer + `">` + escape(hostOf(s.StorefrontURL)) + `</a></p>
</td></tr>
</table></td></tr></table>
</body></html>`,
		Text: title + "\n\n" + mailtext.Body(body) + "\n\n— " + footer + "\n" + s.StorefrontURL + "\nQuestions? Just reply to this email.",
	}
}

func object(raw json.RawMessage) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func nested(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}
