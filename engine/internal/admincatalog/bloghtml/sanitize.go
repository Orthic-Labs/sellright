package bloghtml

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

type attribute struct{ name, value string }

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// policy is the blog's allow-list: rich text and inline infographics.
type policy struct {
	tags, common, selfClosing, valued, dropText map[string]bool
	attributes                                  map[string]map[string]bool
}

func blogPolicy() *policy {
	p := &policy{
		tags: words(`h2 h3 h4 p br hr strong em b i u s mark code sub sup a img ul ol li blockquote pre div span section article aside header footer
			table thead tbody tfoot tr th td caption colgroup col figure figcaption svg path circle rect line polyline polygon g text tspan defs use symbol title desc
			linearGradient radialGradient stop clipPath mask`),
		common:      words("style class id"), // and data-*
		selfClosing: words("img br hr area base basefont input link meta col"),
		dropText:    words("script style textarea option xmp"), // their text goes with them
		// Of the attributes allowed anywhere, those that mean nothing without a value. alt is not one of them.
		valued:     words("class colspan height href id loading rel rowspan scope span src style target title width"),
		attributes: map[string]map[string]bool{},
	}
	for tag, names := range map[string]string{
		"a": "href title target rel", "img": "src alt width height loading", "td": "colspan rowspan", "th": "colspan rowspan scope", "col": "span", "colgroup": "span",
		"svg":    "xmlns viewBox width height fill stroke stroke-width aria-label role",
		"path":   "d fill stroke stroke-width stroke-linecap stroke-linejoin opacity",
		"circle": "cx cy r fill stroke stroke-width opacity", "rect": "x y width height rx ry fill stroke stroke-width opacity",
		"line": "x1 y1 x2 y2 stroke stroke-width", "polyline": "points fill stroke stroke-width", "polygon": "points fill stroke stroke-width",
		"g": "transform fill stroke opacity", "text": "x y fill font-size font-family text-anchor", "tspan": "x y dx dy",
		"linearGradient": "id x1 y1 x2 y2 gradientUnits", "radialGradient": "id cx cy r fx fy gradientUnits", "stop": "offset stop-color stop-opacity",
		"use": "href x y width height", "clipPath": "id", "mask": "id",
	} {
		p.attributes[tag] = words(names)
	}
	return p
}

func (p *policy) allows(tag, name string) bool {
	return p.common[name] || p.attributes[tag][name] || strings.HasPrefix(name, "data-") && !strings.ContainsAny(name, "  ")
}

// Which open elements a start tag ends. Only the elements named here behave that way in the source's parser.
func impliesClose(name string) string {
	switch name {
	case "tr":
		return "tr th td"
	case "th":
		return "th"
	case "td":
		return "thead th td"
	case "body":
		return "head link script"
	case "a", "li", "option":
		return name
	case "h1", "h2", "h3", "h4", "h5", "h6":
		return "h1 h2 h3 h4 h5 h6 p"
	case "select", "input", "output", "button", "datalist", "textarea":
		return "input option optgroup select button datalist textarea"
	case "optgroup":
		return "optgroup option"
	case "dd", "dt":
		return "dd dt"
	case "rt", "rp":
		return "rt rp"
	case "tbody", "tfoot":
		return "thead tbody"
	case "p", "address", "article", "aside", "blockquote", "details", "div", "dl", "fieldset", "figcaption", "figure", "footer", "form", "header", "hr", "main", "nav", "ol",
		"pre", "section", "table", "ul":
		return "p"
	}
	return ""
}

func void(name string) bool {
	switch name {
	case "area", "base", "basefont", "br", "col", "command", "embed", "frame", "hr", "img", "input", "isindex", "keygen", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func integration(name string) bool {
	switch name {
	case "mi", "mo", "mn", "ms", "mtext", "annotation-xml", "foreignObject", "desc", "title":
		return true
	}
	return false
}

// svgName restores the capitals of an SVG element, which an HTML parser lowers first.
func svgName(name string) string {
	for _, n := range strings.Fields(`altGlyph altGlyphDef altGlyphItem animateColor animateMotion animateTransform clipPath feBlend feColorMatrix feComponentTransfer feComposite
		feConvolveMatrix feDiffuseLighting feDisplacementMap feDistantLight feDropShadow feFlood feFuncA feFuncB feFuncG feFuncR feGaussianBlur feImage feMerge feMergeNode feMorphology
		feOffset fePointLight feSpecularLighting feSpotLight feTile feTurbulence foreignObject glyphRef linearGradient radialGradient textPath`) {
		if strings.EqualFold(n, name) {
			return n
		}
	}
	return name
}

type context int

const (
	htmlContext context = iota
	svgContext
	mathContext
)

// parser turns tokens into elements with the source's rules for unclosed and misplaced tags, and feeds the writer.
type parser struct {
	w       *writer
	stack   []string // outermost first
	foreign []context
	tag     string
	open    bool // attributes are being collected
	attrs   []attribute
	name    string
	value   strings.Builder
}

func (p *parser) context() context { return p.foreign[len(p.foreign)-1] }
func (p *parser) inForeign() bool  { return p.context() != htmlContext }

func (p *parser) text(s string) { p.w.text(s) }
func (p *parser) cdata(s string) {
	if p.inForeign() {
		p.w.text(s)
	}
}

func (p *parser) tagName(raw string) string {
	name := jsnum.Lower(raw)
	switch {
	case p.context() == svgContext:
		return svgName(name)
	case len(p.foreign) > 1:
		if n := svgName(name); n != name && slices.Contains(p.stack, n) {
			return n
		}
	}
	if !p.inForeign() && name == "image" {
		return "img"
	}
	return name
}

func (p *parser) openTagName(raw string) { p.start(p.tagName(raw)) }

func (p *parser) start(name string) {
	p.tag = name
	if name == "form" && slices.Contains(p.stack, "form") { // a second form is ignored
		p.tag = ""
		return
	}
	if ends := words(impliesClose(name)); len(ends) > 0 {
		for len(p.stack) > 0 && ends[p.stack[len(p.stack)-1]] {
			p.pop()
		}
	}
	if !void(name) {
		p.stack = append(p.stack, name)
		switch {
		case name == "svg":
			p.foreign = append(p.foreign, svgContext)
		case name == "math":
			p.foreign = append(p.foreign, mathContext)
		case integration(name):
			p.foreign = append(p.foreign, htmlContext)
		}
	}
	p.open, p.attrs = true, nil
}

func (p *parser) openTagEnd() {
	if p.open {
		p.w.open(p.tag, p.attrs)
		p.open = false
	}
	if void(p.tag) {
		p.w.close(p.tag)
	}
	p.tag = ""
}

func (p *parser) selfClosing() {
	if !p.inForeign() {
		p.openTagEnd()
		return
	}
	p.closeCurrent()
}

func (p *parser) closeCurrent() {
	name := p.tag
	p.openTagEnd()
	if n := len(p.stack); n > 0 && p.stack[n-1] == name {
		p.pop()
	}
}

func (p *parser) pop() {
	name := p.stack[len(p.stack)-1]
	p.stack = p.stack[:len(p.stack)-1]
	if name == "svg" || name == "math" || integration(name) {
		p.foreign = p.foreign[:len(p.foreign)-1]
	}
	p.w.close(name)
}

func (p *parser) closeTag(raw string) {
	name := p.tagName(raw)
	if void(name) {
		if name == "br" { // "</br>" is a line break
			p.w.open("br", nil)
			p.w.close("br")
		}
		return
	}
	for i := len(p.stack) - 1; i >= 0; i-- {
		if p.stack[i] == name {
			for len(p.stack) > i {
				p.pop()
			}
			return
		}
	}
	if name == "p" { // "</p>" alone is an empty paragraph
		p.start("p")
		p.closeCurrent()
	}
}

func (p *parser) attributeName(name string) { p.name = name }
func (p *parser) attributeData(s string)    { p.value.WriteString(s) }
func (p *parser) attributeEnd() {
	if p.open && !slices.ContainsFunc(p.attrs, func(a attribute) bool { return a.name == p.name }) { // the first of two counts
		p.attrs = append(p.attrs, attribute{p.name, p.value.String()})
	}
	p.value.Reset()
}

const maxIframeDepth = 8 // how deep the text of nested iframes is still read as HTML

type frame struct {
	tag     string
	skipped bool
}

// writer keeps what the policy allows. A tag it does not allow is dropped and its content kept.
type writer struct {
	p       *policy
	out     strings.Builder
	stack   []frame
	silent  int // depth inside an element whose text is dropped
	iframes int
}

var validName = regexp.MustCompile(`^[^\x00\t\n\f\r /<=>]+$`)

func (w *writer) open(name string, attrs []attribute) {
	if w.silent > 0 {
		w.silent++
		return
	}
	if name == "a" {
		attrs = safeLink(attrs)
	}
	allowed := w.p.tags[name]
	w.stack = append(w.stack, frame{name, !allowed})
	if !allowed {
		if w.p.dropText[name] {
			w.silent = 1
		}
		return
	}
	w.out.WriteString("<" + name)
	for _, a := range attrs {
		if !validName.MatchString(a.name) || a.value == "" && w.p.valued[a.name] || !w.p.allows(name, a.name) {
			continue
		}
		if (a.name == "href" || a.name == "src") && unsafeURL(a.value) {
			continue
		}
		if a.name == "style" {
			v, err := style(name, a.value)
			if err != nil || v == "" {
				continue
			}
			a.value = v
		}
		w.out.WriteString(" " + a.name)
		if a.value != "" {
			w.out.WriteString(`="` + strings.ReplaceAll(escape(a.value), `"`, "&quot;") + `"`)
		} else if a.name == "alt" {
			w.out.WriteString(`=""`)
		}
	}
	if w.p.selfClosing[name] {
		w.out.WriteString(" />")
	} else {
		w.out.WriteString(">")
	}
}

func (w *writer) text(s string) {
	if w.silent > 0 {
		return
	}
	if n := len(w.stack); n > 0 && w.stack[n-1].tag == "iframe" && w.iframes < maxIframeDepth {
		w.out.WriteString(sanitize(w.p, s, w.iframes+1))
		return
	}
	w.out.WriteString(escape(s))
}

func (w *writer) close(name string) {
	if w.silent > 0 {
		if w.silent--; w.silent > 0 {
			return
		}
	}
	n := len(w.stack)
	if n == 0 || w.stack[n-1].tag != name {
		return
	}
	f := w.stack[n-1]
	w.stack = w.stack[:n-1]
	if !f.skipped && !w.p.selfClosing[name] {
		w.out.WriteString("</" + name + ">")
	}
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func escape(s string) string { return escaper.Replace(s) }

var (
	scriptScheme = regexp.MustCompile(`^[` + jsval.SpaceClass + `]*(?i:javascript|vbscript|data|file):`)
	webScheme    = regexp.MustCompile(`^(?i:https?)://`)
	anyScheme    = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9.\-+]*):`)
	relative     = regexp.MustCompile(`^[/\\]{2}`)
)

// safeLink opens every link in a new tab without a referrer, and completes a bare domain.
func safeLink(attrs []attribute) []attribute {
	out := slices.Clone(attrs)
	set := func(name, value string) {
		for i := range out {
			if out[i].name == name {
				out[i].value = value
				return
			}
		}
		out = append(out, attribute{name, value})
	}
	set("target", "_blank")
	set("rel", "noopener noreferrer")
	i := slices.IndexFunc(out, func(a attribute) bool { return a.name == "href" })
	if i < 0 || out[i].value == "" {
		return out
	}
	href := out[i].value
	switch {
	case scriptScheme.MatchString(href):
		return slices.Delete(out, i, i+1)
	case !webScheme.MatchString(href) && !strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "#") && !strings.HasPrefix(href, "mailto:"):
		out[i].value = "https://" + href
	}
	return out
}

// cleanHref drops what a browser ignores in a URL: control characters, spaces and comments.
func cleanHref(href string) string {
	href = strings.Map(func(r rune) rune {
		if r <= ' ' {
			return -1
		}
		return r
	}, href)
	for {
		from := strings.Index(href, "<!--")
		if from < 0 {
			return href
		}
		to := strings.Index(href[from+4:], "-->")
		if to < 0 {
			return href
		}
		href = href[:from] + href[from+4+to+3:]
	}
}

// unsafeURL reports a scheme outside the allow-list, or an address without one ("//host").
func unsafeURL(href string) bool {
	href = cleanHref(href)
	m := anyScheme.FindStringSubmatch(href)
	if m == nil {
		return relative.MatchString(href)
	}
	switch strings.ToLower(m[1]) {
	case "https", "http", "data", "mailto":
		return false
	}
	return true
}

func sanitize(p *policy, s string, iframes int) string {
	w := &writer{p: p, iframes: iframes}
	ps := &parser{w: w, foreign: []context{htmlContext}}
	(&tokenizer{src: s, out: ps}).run()
	for i := len(ps.stack) - 1; i >= 0; i-- {
		w.close(ps.stack[i])
	}
	return w.out.String()
}

// Sanitize returns the markup that may be published.
func Sanitize(s string) string { return sanitize(blogPolicy(), s, 0) }

var (
	tagText  = regexp.MustCompile(`<[^>]+>`)
	common   = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&nbsp;", " ", "&#39;", "'")
	lastWord = regexp.MustCompile(`[` + jsval.SpaceClass + `]+[^` + jsval.SpaceClass + `]*$`)
)

const (
	excerptLength = 160 // UTF-16 units
	wordsInMinute = 225.0
)

// Excerpt is the beginning of the text of sanitised markup, cut at a word.
func Excerpt(markup string) string {
	text := jsval.CollapseSpace(common.Replace(tagText.ReplaceAllString(markup, " ")))
	if jsnum.Len(text) <= excerptLength {
		return text
	}
	return lastWord.ReplaceAllString(jsval.Slice(text, excerptLength-3), "") + "..."
}

// ReadingMinutes is at least one.
func ReadingMinutes(markup string) int64 {
	n := len(strings.FieldsFunc(tagText.ReplaceAllString(markup, " "), jsval.IsSpace))
	return int64(max(1, jsnum.Round(float64(n)/wordsInMinute)))
}
