// Package trialmail renders the mail that carries a trial key.
//
// layout.go and text.go are a private copy of internal/effects, whose layout helpers are not exported. Move Render there
// as a method of effects.Service and delete the copy.
package trialmail

import (
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Config is the deployment's mail identity.
type Config = effects.Config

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

// sender is who a message comes from.
type sender struct {
	name, storefrontURL string
	theme               theme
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

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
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
		Text: title + "\n\n" + textBody(body) + "\n\n— " + footer + "\n" + s.storefrontURL + "\nQuestions? Just reply to this email.",
	}
}
