/**
 * Shared email shell (plan 3.8; redesigned #468). Every template wraps its body here; the store's theme tokens
 * (theme.ts) supply fonts, colours, logo and footer.
 *
 * Built for mail clients, not browsers: table layout, inline styles on everything that matters (a <style> block only
 * adds the phone-width tweaks and element defaults that Gmail/Apple Mail/Outlook honour), a 600px card, bulletproof
 * buttons, a hidden preheader (the inbox preview line) and no images other than the optional logo.
 */
import { textBody as stripTags } from './text-body.js';
import { DEFAULT_EMAIL_THEME, type EmailTheme, type EmailThemeColors } from './theme.js';

export interface StoreCtx {
  name: string;
  currency: string;
  storefrontUrl: string;
  fromEmail: string;
  /** Resolved per store via resolveEmailTheme(store.config). Omitted = engine defaults. */
  theme?: EmailTheme;
}

export const escape = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));

export const themeOf = (store: StoreCtx): EmailTheme => store.theme ?? DEFAULT_EMAIL_THEME;
export const colorsOf = (store: StoreCtx): EmailThemeColors => themeOf(store).colors;

const hostOf = (url: string): string => {
  try { return new URL(url).host.replace(/^www\./, ''); } catch { return url; }
};

/** Bulletproof call-to-action button (renders as a button in Outlook too). */
export const button = (store: StoreCtx, url: string, label: string): string => {
  const c = colorsOf(store);
  return `<table role="presentation" cellpadding="0" cellspacing="0" border="0" style="margin:24px 0"><tr><td style="border-radius:6px;background:${c.button}"><a href="${escape(url)}" style="display:inline-block;padding:13px 26px;font-size:15px;font-weight:600;line-height:1.2;color:${c.buttonText};text-decoration:none;border-radius:6px">${escape(label)}</a></td></tr></table>`;
};

/** The raw link under a button, for clients that block buttons or when the button is cut off. */
export const linkFallback = (store: StoreCtx, url: string): string =>
  `<p style="font-size:13px;color:${colorsOf(store).muted}">Or paste this link into your browser:<br><span style="word-break:break-all">${escape(url)}</span></p>`;

/** A tinted box inside the card. */
export const panel = (store: StoreCtx, inner: string): string =>
  `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:20px 0"><tr><td style="background:${colorsOf(store).surface};border-radius:8px;padding:18px 20px">${inner}</td></tr></table>`;

/** A one-time code or key, large and monospaced. */
export const codeBox = (store: StoreCtx, code: string, size = 24): string =>
  panel(store, `<p style="margin:0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:${size}px;letter-spacing:${size >= 20 ? 4 : 1}px;text-align:center;word-break:break-all;color:${colorsOf(store).text}">${escape(code)}</p>`);

/** Small muted note. */
export const note = (store: StoreCtx, html: string): string =>
  `<p style="font-size:13px;line-height:1.55;color:${colorsOf(store).muted}">${html}</p>`;

/** Label/value rows (values are HTML the caller has already escaped). */
export const detailRows = (store: StoreCtx, rows: Array<[string, string]>): string => {
  const c = colorsOf(store);
  return `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:16px 0">${rows.map(([k, v]) =>
    `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${c.rule};font-size:14px;color:${c.muted};white-space:nowrap;vertical-align:top;width:38%">${escape(k)}</td><td style="padding:7px 0;border-bottom:1px solid ${c.rule};font-size:14px;color:${c.text};vertical-align:top">${v}</td></tr>`).join('')}</table>`;
};

/** Section heading inside the body. */
export const sectionHeading = (store: StoreCtx, text: string): string =>
  `<h2 style="margin:28px 0 10px;font-family:${themeOf(store).headingFont};font-size:13px;font-weight:700;letter-spacing:1.2px;text-transform:uppercase;color:${colorsOf(store).muted}">${escape(text)}</h2>`;

export const renderEmailShell = (store: StoreCtx, title: string, body: string, opts: { preheader?: string; subject?: string } = {}) => {
  const t = themeOf(store);
  const c = t.colors;
  const footerLabel = t.footerText ?? store.name;
  const host = hostOf(store.storefrontUrl);
  const logo = t.logoUrl
    ? `<img src="${escape(t.logoUrl)}" alt="" width="56" height="56" style="display:block;margin:0 auto 10px;border:0;width:56px;height:56px">`
    : '';
  const wordmark = `<a href="${escape(store.storefrontUrl)}" style="font-family:${t.headingFont};font-size:15px;font-weight:700;letter-spacing:3px;text-transform:uppercase;color:${c.text};text-decoration:none">${escape(store.name)}</a>`;
  const preheader = opts.preheader
    ? `<div style="display:none;max-height:0;overflow:hidden;mso-hide:all;font-size:1px;line-height:1px;color:${c.background};opacity:0">${escape(opts.preheader)}${'&#8204;&nbsp;'.repeat(40)}</div>`
    : '';
  return {
    // Strip CR/LF from the subject — titles interpolate caller data (e.g. the
    // inviter's email in staffInvite); a newline would otherwise allow SMTP
    // header injection. (HTML-escaping is wrong for a subject; it's not HTML.)
    subject: `[${store.name}] ${opts.subject ?? title}`.replace(/[\r\n]+/g, ' '),
    html: `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light"><meta name="supported-color-schemes" content="light"><title>${escape(title)}</title>
<style>
  body{margin:0;padding:0;background:${c.background}}
  p{margin:0 0 16px}
  a{color:${c.accent}}
  ul{margin:0 0 16px;padding-left:20px}
  li{margin:0 0 6px}
  @media (max-width:620px){
    .sr-card{padding:28px 20px !important}
    .sr-outer{padding:16px 8px !important}
    .sr-col{display:block !important;width:100% !important;padding:0 0 16px !important}
    .sr-h1{font-size:22px !important}
  }
</style></head>
<body style="margin:0;padding:0;background:${c.background}">
${preheader}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background:${c.background}"><tr><td align="center" class="sr-outer" style="padding:32px 16px">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="max-width:600px">
<tr><td align="center" style="padding:0 0 22px">${logo}${wordmark}</td></tr>
<tr><td class="sr-card" style="background:${c.card};border-radius:10px;padding:40px 40px 32px;font-family:${t.fontFamily};font-size:15px;line-height:1.6;color:${c.text}">
<h1 class="sr-h1" style="margin:0 0 20px;font-family:${t.headingFont};font-size:26px;line-height:1.25;font-weight:700;color:${c.text}">${escape(title)}</h1>
${body}
</td></tr>
<tr><td align="center" style="padding:24px 16px 8px;font-family:${t.fontFamily};font-size:12px;line-height:1.6;color:${c.footer}">
<p style="margin:0 0 6px">Questions? Just reply to this email.</p>
<p style="margin:0">${escape(footerLabel)} · <a href="${escape(store.storefrontUrl)}" style="color:${c.footer}">${escape(host)}</a></p>
</td></tr>
</table></td></tr></table>
</body></html>`,
    text: `${title}\n\n${stripTags(body)}\n\n— ${footerLabel}\n${store.storefrontUrl}\nQuestions? Just reply to this email.`,
  };
};
