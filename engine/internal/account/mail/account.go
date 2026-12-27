package mail

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Send queues a message in the caller's transaction: a rolled-back request mails nothing. dedupeKey "" is none.
func (s Sender) Send(ctx context.Context, tx *tenancy.Tx, kind, to, dedupeKey string, m Message) error {
	_, err := effects.EnqueueEmail(ctx, tx, effects.Email{Kind: kind, Recipient: to, From: s.From, DedupeKey: dedupeKey, Message: m})
	return err
}

// TeamAddress is the store's own inbox: its setting, then the deployment's. contactEmail is CONTACT_EMAIL.
func TeamAddress(cfg effects.Config, config json.RawMessage, contactEmail string) string {
	own, _ := nested(object(config), "notifications")["contactEmail"].(string)
	return cmp.Or(jsnum.Trim(own), configText(config, "contactEmail"), contactEmail, cfg.SMTPFrom)
}

// SendTeam queues a message for the store's own inbox. A reply to it goes to replyTo, the customer.
func (s Sender) SendTeam(ctx context.Context, tx *tenancy.Tx, kind, to, replyTo, dedupeKey string, m Message) error {
	payload, err := jsonx.Marshal(struct {
		To      string `json:"to"`
		From    string `json:"from,omitempty"`
		ReplyTo string `json:"replyTo"`
		Subject string `json:"subject"`
		HTML    string `json:"html"`
		Text    string `json:"text"`
	}{to, s.From, replyTo, m.Subject, m.HTML, m.Text})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO email_outbox (store_id, kind, recipient, payload, dedupe_key) VALUES ($1, $2, $3, $4::text::jsonb, nullif($5, '')) ON CONFLICT DO NOTHING",
		tx.StoreID(), kind, to, string(payload), dedupeKey)
	return err
}

func (s Sender) linkFallback(url string) string {
	return `<p style="font-size:13px;color:` + s.theme.colors.muted + `">Or paste this link into your browser:<br><span style="word-break:break-all">` + escape(url) + `</span></p>`
}

func (s Sender) note(html string) string {
	return `<p style="font-size:13px;line-height:1.55;color:` + s.theme.colors.muted + `">` + html + `</p>`
}

func (s Sender) codeBox(code string) string {
	return s.panel(`<p style="margin:0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:24px;letter-spacing:4px;text-align:center;word-break:break-all;color:` +
		s.theme.colors.text + `">` + escape(code) + `</p>`)
}

// detailRows takes labels as text and values as HTML the caller has escaped.
func (s Sender) detailRows(rows ...[2]string) string {
	c := s.theme.colors
	out := table + ` style="margin:16px 0">`
	for _, r := range rows {
		out += `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ` + c.rule + `;font-size:14px;color:` + c.muted + `;white-space:nowrap;vertical-align:top;width:38%">` + escape(r[0]) +
			`</td><td style="padding:7px 0;border-bottom:1px solid ` + c.rule + `;font-size:14px;color:` + c.text + `;vertical-align:top">` + r[1] + `</td></tr>`
	}
	return out + `</table>`
}

func (s Sender) VerifyEmail(url string) Message {
	return s.shell("Verify your email", `<p>Welcome to `+escape(s.Name)+`! Please confirm this is your email address:</p>
`+s.button(url, "Verify email")+`
`+s.linkFallback(url)+`
`+s.note("If you didn't create this account, ignore this email and don't press the button."), "One click to confirm your email address", "")
}

func (s Sender) PasswordReset(url string, hours int) Message {
	return s.shell("Reset your password", `<p>Someone (hopefully you) asked to reset the password for your `+escape(s.Name)+` account. The link works for `+strconv.Itoa(hours)+` hours:</p>
`+s.button(url, "Reset password")+`
`+s.linkFallback(url)+`
`+s.note("If you didn't ask, ignore this email — your password stays the same."), "Use this link to choose a new password", "")
}

// MagicLink carries the sign-in link and the code that does the same. minutes is the lifetime as JavaScript prints it.
func (s Sender) MagicLink(url, minutes, code string) Message {
	return s.shell("Sign in to your account", `<p>Use this link within `+minutes+` minutes to sign in to your `+escape(s.Name)+` account. No password needed.</p>
`+s.button(url, "Sign in")+`
<p>Or type this code on the sign-in page, with this email address, within `+minutes+` minutes:</p>
`+s.codeBox(code)+`
`+s.note("The link and the code work once, and using either one cancels the other.")+`
`+s.note("If you didn't request this, you can ignore this email."), "Your sign-in code: "+code, "")
}

// FederatedConfirm says nothing about whether the address has an account.
func (s Sender) FederatedConfirm(url, provider, email string, minutes int) Message {
	return s.shell("Confirm your "+provider+" sign-in", `<p>Someone asked to sign in to `+escape(s.Name)+` with the `+escape(provider)+` account <strong>`+escape(email)+`</strong>. To continue, confirm within `+strconv.Itoa(minutes)+` minutes:</p>
`+s.button(url, "Review and confirm")+`
<p>Open this link in the same browser where you started signing in. If you're reading this on a different device, open this email in the browser where you started. Starting again sends a new link and replaces this one.</p>
`+s.note("If you didn't try to sign in with "+escape(provider)+", ignore this email — nothing happens unless the link is confirmed."), "Confirm your "+provider+" sign-in", "")
}

func (s Sender) PasskeyManage(url string, minutes int) Message {
	return s.shell("Confirm passkey changes on "+s.Name, `<p>Someone signed in to your `+escape(s.Name)+` account asked to add or remove a passkey. To allow it, confirm from the same browser:</p>
`+s.button(url, "Confirm passkey changes")+`
<p>Open this link in the same browser where you asked, within `+strconv.Itoa(minutes)+` minutes. It works once.</p>
`+s.note("If you didn't ask for this, ignore this email — nothing changes unless the link is confirmed, and you can sign out everywhere from your account page."),
		"Confirm the passkey change on your account", "")
}

func (s Sender) EmailChange(url, newEmail string, hours int) Message {
	return s.shell("Confirm your new email address", `<p>You asked to change the email address on your `+escape(s.Name)+` account to <strong>`+escape(newEmail)+`</strong>.</p>
<p>Confirm the change within `+strconv.Itoa(hours)+` hours:</p>
`+s.button(url, "Confirm new email")+`
`+s.linkFallback(url)+`
`+s.note("If you didn't request this, ignore this email — your sign-in address stays the same."), "Confirm the change to your sign-in email", "")
}

// EmailChanged goes to the abandoned address, so that the owner learns of a change somebody else made.
func (s Sender) EmailChanged(newEmail string) Message {
	return s.shell("Your account email address was changed", `<p>The sign-in email address on your `+escape(s.Name)+` account was changed to <strong>`+escape(newEmail)+`</strong>.</p>
<p>If you made this change, no action is needed.</p>
`+s.panel(`<p style="margin:0"><strong>Didn't make this change?</strong> Someone else may have access to your account. Reply to this email right away and we'll secure it.</p>`),
		"Security notice: your sign-in email changed", "")
}
