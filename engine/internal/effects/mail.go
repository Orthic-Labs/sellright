package effects

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/mailtext"
)

// Message is a rendered e-mail.
type Message struct{ Subject, HTML, Text string }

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

// sender is who a message comes from.
type sender struct {
	name, storefrontURL, from string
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

func appValue(raw, appKey string) (value string) {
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

// singleApp is the one app every line belongs to, or "": a mixed order is the store's own.
func singleApp(keys []*string) string {
	var out []string
	for _, k := range keys {
		if k != nil {
			out = append(out, jsnum.Lower(jsnum.Trim(*k)))
		}
	}
	if out = distinct(out); len(out) == 1 {
		return out[0]
	}
	return ""
}

func configText(config json.RawMessage, key string) string {
	s, _ := object(config)[key].(string)
	return jsnum.Trim(s)
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// storeSender resolves the mail identity, most specific first: the app's environment override, the store's own config,
// the deployment default. A store's mail must not link to another store's shop.
func (s *Service) storeSender(name string, config json.RawMessage, appKey string) sender {
	return sender{name: first(appValue(s.cfg.NameByApp, appKey), name), storefrontURL: s.storefrontURL(config, appKey),
		from: s.fromAddress(config, appKey), theme: resolveTheme(config)}
}

func (s *Service) storefrontURL(config json.RawMessage, appKey string) string {
	u := strings.TrimRight(jsnum.Trim(first(appValue(s.cfg.StorefrontBy, appKey), configText(config, "storefrontUrl"), s.cfg.StorefrontURL)), "/")
	if !webURL(u) {
		return s.cfg.StorefrontURL
	}
	return u
}

func (s *Service) fromAddress(config json.RawMessage, appKey string) string {
	return first(appValue(s.cfg.FromByApp, appKey), configText(config, "emailFrom"), configText(config, "fromEmail"), s.cfg.SMTPFrom)
}

func subject(store, title string) string {
	return lineBreaks.ReplaceAllString("["+store+"] "+title, " ") // a line break here would inject a mail header
}

const table = `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"`

func (s sender) button(url, label string) string {
	c := s.theme.colors
	return `<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin:24px 0"><tr><td style="border-radius:6px;background:` + c.button +
		`"><a href="` + escape(url) + `" style="display:inline-block;padding:13px 26px;font-size:15px;font-weight:600;line-height:1.2;color:` + c.buttonText +
		`;text-decoration:none;border-radius:6px">` + escape(label) + `</a></td></tr></table>`
}

func (s sender) panel(inner string) string {
	return table + ` style="margin:20px 0"><tr><td style="background:` + s.theme.colors.surface + `;border-radius:8px;padding:18px 20px">` + inner + `</td></tr></table>`
}

func (s sender) section(text string) string {
	return `<h2 style="margin:28px 0 10px;font-family:` + s.theme.headingFont + `;font-size:13px;font-weight:700;letter-spacing:1.2px;text-transform:uppercase;color:` +
		s.theme.colors.muted + `">` + escape(text) + `</h2>`
}

// shell wraps a body. preheader is the inbox preview line; subjectText "" uses the title.
func (s sender) shell(title, body, preheader, subjectText string) Message {
	t, c := s.theme, s.theme.colors
	footer := first(t.footer, s.name)
	logo, preview := "", ""
	if t.logoURL != "" {
		logo = `<img src="` + escape(t.logoURL) + `" alt="" width="56" height="56" style="display:block;margin:0 auto 10px;border:0;width:56px;height:56px">`
	}
	if preheader != "" {
		preview = `<div style="display:none;max-height:0;overflow:hidden;mso-hide:all;font-size:1px;line-height:1px;color:` + c.background + `;opacity:0">` +
			escape(preheader) + strings.Repeat("&#8204;&nbsp;", 40) + `</div>`
	}
	link := escape(s.storefrontURL)
	return Message{
		Subject: subject(s.name, first(subjectText, title)),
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
<tr><td align="center" style="padding:0 0 22px">` + logo + `<a href="` + link + `" style="font-family:` + t.headingFont + `;font-size:15px;font-weight:700;letter-spacing:3px;text-transform:uppercase;color:` + c.text + `;text-decoration:none">` + escape(s.name) + `</a></td></tr>
<tr><td class="sr-card" style="background:` + c.card + `;border-radius:10px;padding:40px 40px 32px;font-family:` + t.font + `;font-size:15px;line-height:1.6;color:` + c.text + `">
<h1 class="sr-h1" style="margin:0 0 20px;font-family:` + t.headingFont + `;font-size:26px;line-height:1.25;font-weight:700;color:` + c.text + `">` + escape(title) + `</h1>
` + body + `
</td></tr>
<tr><td align="center" style="padding:24px 16px 8px;font-family:` + t.font + `;font-size:12px;line-height:1.6;color:` + c.footer + `">
<p style="margin:0 0 6px">Questions? Just reply to this email.</p>
<p style="margin:0">` + escape(footer) + ` · <a href="` + link + `" style="color:` + c.footer + `">` + escape(hostOf(s.storefrontURL)) + `</a></p>
</td></tr>
</table></td></tr></table>
</body></html>`,
		Text: title + "\n\n" + mailtext.Body(body) + "\n\n— " + footer + "\n" + s.storefrontURL + "\nQuestions? Just reply to this email.",
	}
}

// paymentAfterCancelMessage tells an operator that money arrived on an order that can no longer be paid.
func (s sender) paymentAfterCancelMessage(d LatePayment, currency string) Message {
	row := func(label, value string) string {
		return fmt.Sprintf(`<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid %s;font-size:14px;color:%s;white-space:nowrap;width:38%%">%s</td><td style="padding:7px 0;border-bottom:1px solid %s;font-size:14px">%s</td></tr>`,
			s.theme.colors.rule, s.theme.colors.muted, label, s.theme.colors.rule, escape(value))
	}
	order := ""
	if d.OrderCode != "" {
		order = row("Order", d.OrderCode)
	}
	ref := "none"
	if d.ProviderRef != nil {
		ref = *d.ProviderRef
	}
	return s.shell(jsnum.Trim("Payment received on "+strings.ToLower(string(d.OrderState))+" order "+d.OrderCode),
		`<p>A `+escape(d.Method)+` payment settled against an order that is <strong>`+escape(string(d.OrderState))+`</strong>, so it was not marked paid. The money was recorded in the payment ledger. Refund the customer or restore the order, then resolve it under Payment reconciliation.</p>
     `+table+` style="margin:16px 0">
       `+order+`
       `+row("Method", d.Method)+`
       `+row("Reference", ref)+`
       `+row("Amount", jsnum.Trim(fixed2(d.Amount)+" "+currency))+`
     </table>`, "", "")
}
