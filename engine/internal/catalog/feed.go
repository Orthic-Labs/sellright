package catalog

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/stock"
)

// This file shapes feed rows. It reads nothing: feeds.go loads the live tables.

type feedConfig struct {
	storefrontURL, currency, brand                string
	rule                                          money.VariantPriceRule
	productURL                                    string   // path with {slug}
	linkParams                                    []string // option groups that preselect the variant on the product page
	title                                         string   // "" is "<product> - <variant>"
	groupBySKU                                    bool
	assetBase                                     string
	googleCategory, productType, facebookCategory string
	ageGroup, gender, material, pattern           string
	sizeSystem, sizeType, shippingWeight, style   string
	labels                                        [5]string
}

var errFeedConfig = errors.New("store.config.feeds holds a value of the wrong type")

func trimSlashes(s string) string { return strings.TrimRight(s, "/") }

// feedConfigFor lays store.config.feeds over the defaults. A store that configured nothing still gets a valid feed.
func feedConfigFor(st *Store, storefrontURL string) (feedConfig, error) {
	config := jsval.Parse(st.Config)
	cfg := jsval.Get(config, "feeds")
	var bad error
	text := func(v any, def string) string { // for values that are used as text
		if v == nil {
			return def
		}
		s, ok := v.(string)
		if !ok {
			bad = errFeedConfig
		}
		return s
	}
	cell := func(key, def string) string { // for values that are only written out
		if v := jsval.Get(cfg, key); v != nil {
			return jsval.String(v)
		}
		return def
	}
	c := feedConfig{
		storefrontURL: trimSlashes(text(jsval.Get(config, "storefrontUrl"), storefrontURL)),
		currency:      jsval.Upper(st.Currency), brand: cell("brand", st.Name), rule: money.VariantPriceRuleFromConfig(st.Config),
		productURL:     text(jsval.Get(cfg, "productUrlPattern"), "/products/{slug}"),
		groupBySKU:     jsval.Get(cfg, "itemGroupId") == "skuBase",
		googleCategory: cell("googleProductCategory", ""), productType: cell("productType", ""), facebookCategory: cell("fbProductCategory", ""),
		ageGroup: cell("ageGroup", "adult"), gender: cell("gender", "unisex"), material: cell("material", ""), pattern: cell("pattern", ""),
		sizeSystem: cell("sizeSystem", ""), sizeType: cell("sizeType", ""), shippingWeight: cell("shippingWeight", ""), style: cell("style", ""),
	}
	c.title, _ = jsval.Text(jsval.Get(cfg, "titleTemplate"))
	c.assetBase = trimSlashes(text(jsval.Get(cfg, "assetBaseUrl"), c.storefrontURL+"/assets"))
	if !strings.Contains(c.productURL, "{slug}") {
		c.productURL = "/products/{slug}"
	}
	if list, ok := jsval.Get(cfg, "variantLinkParams").([]any); ok {
		for _, v := range list {
			if g := trimLower(jsval.String(v)); g != "" && !slices.Contains(c.linkParams, g) {
				c.linkParams = append(c.linkParams, g)
			}
		}
	}
	if list, ok := jsval.Get(cfg, "customLabels").([]any); ok {
		for i, v := range list[:min(len(list), len(c.labels))] {
			c.labels[i] = jsval.String(v)
		}
	}
	return c, bad
}

type feedRow struct {
	variantID, sku, variantName                 string
	prices                                      money.VariantPrices
	fulfillment                                 string
	barcode                                     *string
	productID, productSlug, productName         string
	description, vendor, productType, feedTitle *string
	image                                       *string
	moreImages                                  []string
	stock                                       stock.Quantities
	options                                     map[string]string // by group name, trimmed and in lower case
}

type feedItem struct {
	id, title, description, link, image, moreImages, price, salePrice, availability, brand, group, color, size, gtin, mpn, identified, productType string
}

func value(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func amount(cents int64, currency string) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	n := strconv.FormatInt(cents+1000, 10) // keeps both digits of the fraction
	whole := strconv.FormatInt(cents/100, 10)
	return sign + whole + "." + n[len(n)-2:] + " " + currency
}

func (r *feedRow) availability() string {
	switch {
	case r.prices.IsPreOrder:
		return "preorder"
	case r.fulfillment != "physical":
		return "in stock"
	case r.stock.Sellable() == 0:
		return "out of stock"
	case r.stock.ShipsNow() == 0:
		return "backorder" // only incoming units remain
	}
	return "in stock"
}

var absolute = regexp.MustCompile(`^[Hh][Tt][Tt][Pp][Ss]?://`)

func assetURL(path, base string) string {
	if path == "" || absolute.MatchString(path) {
		return path
	}
	rel := strings.TrimLeft(path, "/")
	if strings.HasSuffix(base, "/assets") {
		rel = strings.TrimPrefix(rel, "assets/") // the key already carries the mount
	}
	return base + "/" + rel
}

var notCode = regexp.MustCompile(`[^a-z0-9]+`)

// paramCode is the storefront's form of an option value: "Forest green" is "forest-green".
func paramCode(s string) string {
	return strings.Trim(notCode.ReplaceAllString(trimLower(s), "-"), "-")
}

// titleCase raises each letter a-z that starts a word. Letters outside ASCII are not part of a word here.
func titleCase(s string) string {
	b := []byte(trimLower(s))
	word := func(c byte) bool {
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_'
	}
	inside := false
	for i, c := range b {
		if !inside && 'a' <= c && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
		inside = word(c)
	}
	return string(b)
}

var (
	blockEnd     = regexp.MustCompile(`<(?:[Bb][Rr]|/[Pp]|/[Ll][Ii]|/[Hh][1-6])[` + jsval.SpaceClass + `]*/?>`)
	tag          = regexp.MustCompile(`<[^<>]*>`)
	angle        = strings.NewReplacer("<", "", ">", "")
	decimalRef   = regexp.MustCompile(`&#([0-9]+);`)
	hexRef       = regexp.MustCompile(`&#[xX]([0-9a-fA-F]+);`)
	namedRef     = regexp.MustCompile(`&([a-zA-Z]+);`)
	errCodePoint = errors.New("a product description holds a character reference beyond U+10FFFF")
)

func entity(name string) (string, bool) {
	switch strings.ToLower(name) {
	case "amp":
		return "&", true
	case "lt":
		return "<", true
	case "gt":
		return ">", true
	case "quot":
		return `"`, true
	case "apos":
		return "'", true
	case "nbsp":
		return " ", true
	case "mdash":
		return "—", true
	case "ndash":
		return "–", true
	case "rsquo":
		return "’", true
	case "lsquo":
		return "‘", true
	case "rdquo":
		return "”", true
	case "ldquo":
		return "“", true
	case "hellip":
		return "…", true
	}
	return "", false
}

// htmlToText reduces rich text to plain text, which is all a feed accepts.
func htmlToText(html string) (string, error) {
	s := blockEnd.ReplaceAllString(html, " ")
	for prev := ""; prev != s; { // removing a tag can form another
		prev, s = s, tag.ReplaceAllString(s, "")
	}
	s = angle.Replace(s)
	var bad error
	reference := func(re *regexp.Regexp, base int) {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			n, err := strconv.ParseUint(re.FindStringSubmatch(m)[1], base, 64)
			if err != nil || n > unicode.MaxRune {
				bad = errCodePoint // the source fails the whole feed here
				return ""
			}
			return string(rune(n)) // half of a surrogate pair is U+FFFD, as written by the source
		})
	}
	reference(decimalRef, 10)
	reference(hexRef, 16)
	s = namedRef.ReplaceAllStringFunc(s, func(m string) string {
		if c, ok := entity(m[1 : len(m)-1]); ok {
			return c
		}
		return m
	})
	return jsval.CollapseSpace(s), bad
}

func (r *feedRow) link(c *feedConfig) string {
	link := c.storefrontURL + strings.Replace(c.productURL, "{slug}", jsval.EncodeComponent(r.productSlug), 1)
	sep := "?"
	if strings.Contains(link, "?") {
		sep = "&"
	}
	for _, g := range c.linkParams {
		if v := r.options[g]; v != "" {
			link += sep + formEscape(g) + "=" + paramCode(v)
			sep = "&"
		}
	}
	return link
}

// formEscape is how URLSearchParams writes a name.
func formEscape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("*-._", c) >= 0:
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		}
	}
	return b.String()
}

var (
	placeholder = regexp.MustCompile(`\{([^}]+)\}`)
	optionKey   = regexp.MustCompile(`^([oO])ption:([^\n\r\x{2028}\x{2029}]+)$`)
)

const titleLimit = 150 // UTF-16 units

func (r *feedRow) title(c *feedConfig) string {
	name := jsnum.Trim(r.variantName)
	if jsnum.Trim(c.title) == "" {
		switch {
		case name != "" && name != r.productName:
			return r.productName + " - " + name
		case r.productName != "":
			return r.productName
		}
		return name
	}
	lookup := func(key string) string {
		switch key {
		case "productName":
			return r.productName
		case "variantName":
			return name
		case "feedTitle":
			if t := jsnum.Trim(value(r.feedTitle)); t != "" {
				return t
			}
			return r.productName
		}
		m := optionKey.FindStringSubmatch(key)
		if m == nil {
			return ""
		}
		v := r.options[trimLower(m[2])]
		if m[1] == "O" {
			return titleCase(v)
		}
		return v
	}
	var parts []string
	for _, segment := range strings.Split(c.title, " – ") { // a segment with an empty placeholder is dropped whole
		empty := false
		text := placeholder.ReplaceAllStringFunc(segment, func(m string) string {
			v := lookup(m[1 : len(m)-1])
			empty = empty || v == ""
			return v
		})
		if text = jsnum.Trim(text); !empty && text != "" {
			parts = append(parts, text)
		}
	}
	return jsval.Slice(strings.Join(parts, " – "), titleLimit)
}

func firstText(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

var skuSuffix = regexp.MustCompile(`-[0-9]+$`)

func (r *feedRow) item(c *feedConfig) (feedItem, error) {
	description, err := htmlToText(value(r.description))
	if err != nil {
		return feedItem{}, err
	}
	i := feedItem{
		id: firstText(r.sku, r.variantID), title: r.title(c), description: firstText(description, r.productName, jsnum.Trim(r.variantName)), link: r.link(c),
		image: assetURL(value(r.image), c.assetBase), price: amount(money.SelectUnitPrice(r.prices, c.rule), c.currency), availability: r.availability(),
		brand: firstText(jsnum.Trim(value(r.vendor)), c.brand), group: r.productID, color: r.options["color"], size: r.options["size"],
		gtin: jsnum.Trim(value(r.barcode)), mpn: jsnum.Trim(r.sku), identified: "FALSE", productType: firstText(jsnum.Trim(value(r.productType)), c.productType),
	}
	if sale := r.prices.SalePrice; sale != nil && *sale < r.prices.Price {
		i.salePrice = amount(*sale, c.currency)
	}
	if c.groupBySKU && r.sku != "" {
		i.group = skuSuffix.ReplaceAllString(r.sku, "")
	}
	if i.gtin != "" || i.mpn != "" {
		i.identified = "TRUE"
	}
	var more []string
	for _, p := range r.moreImages {
		if u := assetURL(p, c.assetBase); u != "" && u != i.image && !slices.Contains(more, u) && len(more) < 10 {
			more = append(more, u)
		}
	}
	i.moreImages = strings.Join(more, ",")
	return i, nil
}

var lineBreaks = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ")

func csvRow(cells ...string) string {
	for i, c := range cells {
		c = strings.ReplaceAll(lineBreaks.Replace(c), `"`, `""`)
		if strings.ContainsAny(c, `",`) {
			c = `"` + c + `"`
		}
		cells[i] = strings.ToValidUTF8(c, string(utf8.RuneError))
	}
	return strings.Join(cells, ",")
}

const (
	googleHeader = "id,title,description,link,image_link,price,availability,condition,brand,google_product_category,product_type,item_group_id,color,size,age_group,gender," +
		"material,pattern,gtin,mpn,identifier_exists,shipping_weight,additional_image_link,size_system,size_type"
	facebookHeader = "id,title,description,availability,condition,price,link,image_link,additional_image_link,brand,google_product_category,fb_product_category," +
		"quantity_to_sell_on_facebook,sale_price,sale_price_effective_date,item_group_id,gender,color,size,age_group,material,pattern,shipping,shipping_weight," +
		"video[0].url,video[0].tag[0],gtin,product_tags[0],product_tags[1],style[0]"
	pinterestHeader = "id,title,description,link,image_link,price,availability,item_group_id,brand,condition,google_product_category,product_type,color,size,gender,age_group," +
		"material,sale_price,additional_image_link,custom_label_0,custom_label_1,custom_label_2,custom_label_3,custom_label_4"
)

var errChannel = errors.New("unknown feed channel")

func renderFeed(channel string, rows []feedRow, c *feedConfig) (string, error) {
	var header string
	var line func(i feedItem) string
	switch channel {
	case "google":
		header, line = googleHeader, func(i feedItem) string {
			return csvRow(i.id, i.title, i.description, i.link, i.image, i.price, i.availability, "new", i.brand, c.googleCategory, i.productType, i.group, i.color, i.size,
				c.ageGroup, c.gender, c.material, c.pattern, i.gtin, i.mpn, i.identified, c.shippingWeight, i.moreImages, c.sizeSystem, c.sizeType)
		}
	case "facebook":
		header, line = facebookHeader, func(i feedItem) string {
			return csvRow(i.id, i.title, i.description, i.availability, "new", i.price, i.link, i.image, i.moreImages, i.brand, c.googleCategory, c.facebookCategory, "",
				i.salePrice, "", i.group, c.gender, i.color, i.size, c.ageGroup, c.material, c.pattern, "", c.shippingWeight, "", "", i.gtin, "", "", c.style)
		}
	case "pinterest":
		header, line = pinterestHeader, func(i feedItem) string {
			return csvRow(i.id, i.title, i.description, i.link, i.image, i.price, i.availability, i.group, i.brand, "new", c.googleCategory, i.productType, i.color, i.size,
				c.gender, c.ageGroup, c.material, i.salePrice, i.moreImages, c.labels[0], c.labels[1], c.labels[2], c.labels[3], c.labels[4])
		}
	default:
		return "", errChannel
	}
	lines := make([]string, 1, len(rows)+1)
	lines[0] = header
	for r := range rows {
		i, err := rows[r].item(c)
		if err != nil {
			return "", err
		}
		lines = append(lines, line(i))
	}
	return strings.Join(lines, "\n"), nil
}

// feedTitle is product.metafields.feeds.title when it is text.
func feedTitle(metafields *string) *string {
	if metafields == nil {
		return nil
	}
	if s, ok := jsval.Text(jsval.Get(jsval.Parse(json.RawMessage(*metafields)), "feeds", "title")); ok {
		return &s
	}
	return nil
}
