# Email theme tokens

Each store can theme its mail through `store.config.emailTheme` (`engine/internal/delivery/mail`). No migration is needed.

```json
{
  "emailTheme": {
    "fontFamily": "Georgia, serif",
    "headingFont": "Georgia, serif",
    "logoUrl": "https://cdn.example.com/logo.png",
    "footerText": "Example Shop",
    "colors": {
      "text": "#222", "muted": "#666", "footer": "#888", "rule": "#eee",
      "button": "#222", "buttonText": "#fff", "surface": "#f6f6f6",
      "background": "#efeff2", "card": "#fff", "accent": "#222"
    }
  }
}
```

All keys are optional. An invalid value keeps its default and affects nothing else.

- Colours: `#rgb` or `#rrggbb`. `accent` (links) defaults to `button`.
- `fontFamily`, `headingFont`: letters, digits, spaces, `,`, `'` and `-`, at most 200 characters. `headingFont` defaults to `fontFamily`.
- `logoUrl`: an `http(s)` URL without spaces, at most 2048 characters.
- `footerText`: at most 120 characters, one line.
