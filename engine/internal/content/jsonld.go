package content

import (
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Every value specific to a store comes from its SEO settings and is left out when it is not set.

const schemaOrg = "https://schema.org"

func organizationLD(c *SEO) jsval.Fields {
	o := jsval.Fields{{Key: "@context", Value: schemaOrg}, {Key: "@type", Value: "Organization"}, {Key: "@id", Value: c.siteURL + "/#organization"}, {Key: "name", Value: c.orgName}, {Key: "url", Value: c.siteURL}}
	optional := func(f *jsval.Fields, key, v string) {
		if v != "" {
			f.Add(key, v)
		}
	}
	optional(&o, "logo", c.orgLogo)
	optional(&o, "image", c.orgImage)
	optional(&o, "description", c.orgDescription)
	if c.founder != nil {
		p := jsval.Fields{{Key: "@type", Value: "Person"}}
		optional(&p, "@id", c.founder.id)
		p.Add("name", c.founder.name)
		o.Add("founder", p)
	}
	if c.contactEmail != "" || c.orgPhone != "" {
		p := jsval.Fields{{Key: "@type", Value: "ContactPoint"}}
		optional(&p, "telephone", c.orgPhone)
		optional(&p, "email", c.contactEmail)
		p.Add("contactType", "customer service")
		o.Add("contactPoint", p)
	}
	if c.address != nil {
		o.Add("address", append(jsval.Fields{{Key: "@type", Value: "PostalAddress"}}, c.address...))
	}
	if c.sameAs != nil {
		o.Add("sameAs", c.sameAs)
	}
	return o
}

func websiteLD(c *SEO) jsval.Fields {
	o := jsval.Fields{{Key: "@context", Value: schemaOrg}, {Key: "@type", Value: "WebSite"}, {Key: "name", Value: c.orgName}, {Key: "url", Value: c.siteURL}}
	if c.searchPath != "" {
		o.Add("potentialAction", jsval.Fields{{Key: "@type", Value: "SearchAction"}, {Key: "target", Value: c.siteURL + c.searchPath + "?q={search_term_string}"},
			{Key: "query-input", Value: "required name=search_term_string"}})
	}
	return o
}

func quantity(d *days) jsval.Fields {
	return jsval.Fields{{Key: "@type", Value: "QuantitativeValue"}, {Key: "minValue", Value: d.min}, {Key: "maxValue", Value: d.max}, {Key: "unitCode", Value: "DAY"}}
}

// absoluteImage makes an asset key a full URL: a crawler would resolve a bare key against the product page.
func absoluteImage(site, ref string) string {
	switch {
	case strings.HasPrefix(ref, "http://"), strings.HasPrefix(ref, "https://"):
	case strings.HasPrefix(ref, "/"):
		ref = site + ref
	default:
		ref = site + "/assets/" + ref
	}
	if strings.Contains(ref, "/assets/") && !strings.Contains(ref, "?") {
		ref += "?preset=xl"
	}
	return ref
}

func (p *offered) availability() string {
	switch {
	case !p.inStock:
		return schemaOrg + "/OutOfStock"
	case p.backorder:
		return schemaOrg + "/BackOrder"
	case p.preOrder:
		return schemaOrg + "/PreOrder"
	}
	return schemaOrg + "/InStock"
}

func productLD(c *SEO, p *offered, now time.Time) jsval.Fields {
	url := c.siteURL + c.ProductPath(p.slug)
	o := jsval.Fields{{Key: "@context", Value: schemaOrg}, {Key: "@type", Value: "Product"}, {Key: "name", Value: p.name}, {Key: "url", Value: url}}
	html := ""
	if p.description != nil {
		html = *p.description
	}
	if d := descriptionWithoutSpecs(html); d != "" {
		o.Add("description", d)
	}
	if len(p.images) > 0 {
		images := make([]string, len(p.images))
		for i, ref := range p.images {
			images[i] = absoluteImage(c.siteURL, ref)
		}
		o.Add("image", images)
	}
	if p.sku != "" {
		o.Add("sku", p.sku)
	}
	o.Add("brand", jsval.Fields{{Key: "@type", Value: "Brand"}, {Key: "name", Value: c.orgName}})
	o.Add("itemCondition", schemaOrg+"/NewCondition")
	if p.price != nil {
		offer := jsval.Fields{{Key: "@type", Value: "Offer"}, {Key: "url", Value: url}, {Key: "priceCurrency", Value: p.currency}, {Key: "price", Value: jsval.Fixed2(float64(*p.price) / 100)},
			{Key: "priceValidUntil", Value: now.Add(365 * 24 * time.Hour).UTC().Format(time.DateOnly)}, {Key: "availability", Value: p.availability()},
			{Key: "itemCondition", Value: schemaOrg + "/NewCondition"}, {Key: "seller", Value: jsval.Fields{{Key: "@type", Value: "Organization"}, {Key: "name", Value: c.orgName}}}}
		if s := c.shipping; s != nil {
			d := jsval.Fields{{Key: "@type", Value: "OfferShippingDetails"},
				{Key: "shippingRate", Value: jsval.Fields{{Key: "@type", Value: "MonetaryAmount"}, {Key: "value", Value: s.rate}, {Key: "currency", Value: p.currency}}},
				{Key: "shippingDestination", Value: jsval.Fields{{Key: "@type", Value: "DefinedRegion"}, {Key: "addressCountry", Value: s.country}}}}
			if s.handling != nil || s.transit != nil {
				t := jsval.Fields{{Key: "@type", Value: "ShippingDeliveryTime"}}
				if s.handling != nil {
					t.Add("handlingTime", quantity(s.handling))
				}
				if s.transit != nil {
					t.Add("transitTime", quantity(s.transit))
				}
				d.Add("deliveryTime", t)
			}
			offer.Add("shippingDetails", []jsval.Fields{d})
		}
		if r := c.returns; r != nil {
			fees := "/ReturnShippingFees"
			if r.free {
				fees = "/FreeReturn"
			}
			offer.Add("hasMerchantReturnPolicy", jsval.Fields{{Key: "@type", Value: "MerchantReturnPolicy"}, {Key: "applicableCountry", Value: r.country},
				{Key: "returnPolicyCategory", Value: schemaOrg + "/MerchantReturnFiniteReturnWindow"}, {Key: "merchantReturnDays", Value: r.days},
				{Key: "returnMethod", Value: schemaOrg + "/ReturnByMail"}, {Key: "returnFees", Value: schemaOrg + fees}})
		}
		o.Add("offers", offer)
	}
	specs := specRows(html)
	for _, s := range specs {
		if bladeMaterial.MatchString(s.label) {
			o.Add("material", s.value)
			break
		}
	}
	if len(specs) > 0 {
		list := make([]jsval.Fields, len(specs))
		for i, s := range specs {
			list[i] = jsval.Fields{{Key: "@type", Value: "PropertyValue"}, {Key: "name", Value: s.label}, {Key: "value", Value: s.value}}
		}
		o.Add("additionalProperty", list)
	}
	return o
}

var (
	bladeMaterial = regexp.MustCompile(`[Bb][Ll][Aa][Dd][Ee] [Mm][Aa][Tt][Ee][Rr][Ii][Aa][Ll]`)
	specsWord     = regexp.MustCompile(`\b[Ss][Pp][Ee][Cc][Ss]?\b`)
	specsEnd      = regexp.MustCompile(`[Ss][Pp][Ee][Cc][Ss]?\b`)
	brTag         = regexp.MustCompile(`<[` + jsval.SpaceClass + `]*[Bb][Rr][` + jsval.SpaceClass + `]*/?[` + jsval.SpaceClass + `]*>`)
	closingBlock  = regexp.MustCompile(`</[` + jsval.SpaceClass + `]*(?:[Pp]|[Dd][Ii][Vv]|[Ll][Ii]|[Hh][1-6])[` + jsval.SpaceClass + `]*>`)
	closingP      = regexp.MustCompile(`</[` + jsval.SpaceClass + `]*[Pp][` + jsval.SpaceClass + `]*>`)
	anyTag        = regexp.MustCompile(`<[^<>]*>`)
	textEntities  = strings.NewReplacer("&nbsp;", " ", "&quot;", `"`, "&#39;", "'", "&apos;", "'", "&amp;", "&")
	noAngles      = strings.NewReplacer("<", "", ">", "")
)

// stripTags extracts text. Removing a tag can form another, hence the loop; no angle bracket survives.
func stripTags(s string) string {
	for prev := ""; prev != s; {
		prev, s = s, anyTag.ReplaceAllString(s, "")
	}
	return noAngles.Replace(s)
}

func plainText(html string) string {
	return jsval.CollapseSpace(textEntities.Replace(stripTags(closingBlock.ReplaceAllString(brTag.ReplaceAllString(html, " "), " "))))
}

// descriptionWithoutSpecs drops the SPECS block, which is published as properties, unless nothing comes before it.
func descriptionWithoutSpecs(html string) string {
	if at := specsWord.FindStringIndex(html); at != nil {
		if lead := plainText(html[:at[0]]); lead != "" {
			return lead
		}
	}
	return plainText(html)
}

type spec struct{ label, value string }

// specRows reads the "Label: value" lines after the word SPECS.
func specRows(html string) []spec {
	at := specsEnd.FindStringIndex(html)
	if at == nil {
		return nil
	}
	tail := strings.TrimLeftFunc(html[at[1]:], jsval.IsSpace)
	tail = stripTags(closingP.ReplaceAllString(brTag.ReplaceAllString(tail, "\n"), "\n"))
	var out []spec
	for line := range strings.SplitSeq(tail, "\n") {
		label, value, ok := strings.Cut(jsnum.Trim(strings.ReplaceAll(line, " ", " ")), ":")
		value = jsnum.Trim(value)
		if n := jsnum.Len(label); !ok || n < 1 || n > 40 || value == "" || strings.ContainsAny(value, "\r  ") {
			continue
		}
		if len(value) > 1 {
			value = strings.TrimSuffix(value, ".")
		}
		if value = jsnum.Trim(value); value != "" {
			out = append(out, spec{jsnum.Trim(label), value})
		}
	}
	return out
}
