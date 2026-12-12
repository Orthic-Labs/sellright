import sanitizeHtml from 'sanitize-html';

export function textBody(html: string): string {
  let text = '';
  const links: string[] = [];
  sanitizeHtml(html, {
    allowedTags: [],
    allowedAttributes: {},
    onOpenTag(tag, attributes) {
      if (tag === 'a') links.push(attributes.href ?? '');
      if (tag === 'br') text += '\n';
      if (tag === 'li') text += '\n• ';
    },
    textFilter(escaped) {
      text += escaped;
      return '';
    },
    onCloseTag(tag) {
      if (tag === 'a') {
        const href = links.pop();
        if (href) text += ` (${href.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!))})`;
      }
      if (tag === 'p' || /^h[1-6]$/.test(tag) || tag === 'table' || tag === 'ul') text += '\n\n';
      // Table cells read as "label  value" on one line; each row on its own line.
      if (tag === 'td' && !/\n\s*$/.test(text)) text += '  ';
      if (tag === 'tr') text += '\n';
    },
  });
  return text.replace(/[ \t]+\n/g, '\n').replace(/\n[ \t]+/g, '\n').replace(/\n{3,}/g, '\n\n').trim();
}
