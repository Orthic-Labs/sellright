package demo

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// What a visitor may make of the demo, by the address parameter "site". The last two are one store with its selling off or on.
const (
	shopSite      = "shop"
	portfolioSite = "portfolio"
	printsSite    = "prints" // a portfolio that also sells
)

const (
	siteCookie   = "sr_site"       // what to make for a visitor whose store is gone
	parkedCookie = "sr_demo_other" // the visitor's other store: its token and CSRF token
)

func knownSite(site string) bool {
	return site == shopSite || site == portfolioSite || site == printsSite
}

// kindOf is the store a site needs.
func kindOf(site string) string {
	if site == printsSite {
		return portfolioSite
	}
	return site
}

// siteFor is what a new visitor gets: what they last looked at, else a shop.
func siteFor(own map[string]string) string {
	if site := own[siteCookie]; knownSite(site) {
		return site
	}
	return shopSite
}

// siteAsked is the site an address asks for, and the address without the question.
func siteAsked(u target) (site, rest string) {
	q, err := url.ParseQuery(u.query)
	if err != nil || !knownSite(q.Get("site")) {
		return "", ""
	}
	site = q.Get("site")
	q.Del("site")
	if rest = u.path; len(q) > 0 {
		rest += "?" + q.Encode()
	}
	return site, rest
}

// parked is the visitor's other store when it is of the wanted kind and still alive.
func (d *Demo) parked(ctx context.Context, own map[string]string, kind string) (*visitor, error) {
	token, csrf, ok := strings.Cut(own[parkedCookie], ".")
	if !ok {
		return nil, nil
	}
	v, err := d.visitorFor(ctx, token)
	if err != nil || v == nil || kindOf(v.site) != kind || sha(csrf) != v.csrfHash {
		return nil, err
	}
	v.csrf = csrf
	return v, nil
}

// become turns the visitor to a site: their other store when they have one, else a new one. The store they leave is kept for
// the way back. The answer is the store they are in now; its cookies are set when it is another one.
func (d *Demo) become(ctx context.Context, w http.ResponseWriter, hostname, site string, v *visitor, own map[string]string) (*visitor, error) {
	if v == nil || kindOf(v.site) != kindOf(site) {
		next, err := d.parked(ctx, own, kindOf(site))
		if err == nil && next == nil {
			next, err = d.provision(ctx, kindOf(site))
		}
		if err != nil {
			return nil, err
		}
		setVisitorCookies(w, next, hostname)
		if csrf := own["sr_csrf"]; v != nil && csrf != "" && sha(csrf) == v.csrfHash {
			w.Header().Add("Set-Cookie", parkedCookie+"="+v.token+"."+csrf+"; HttpOnly"+cookieFlags(hostname))
		}
		v = next
	}
	if err := d.sell(ctx, v, site); err != nil {
		return nil, err
	}
	w.Header().Add("Set-Cookie", siteCookie+"="+site+"; HttpOnly"+cookieFlags(hostname))
	return v, nil
}

// sell switches a portfolio's shop on or off.
func (d *Demo) sell(ctx context.Context, v *visitor, site string) error {
	if v.site == site || kindOf(site) != portfolioSite {
		return nil
	}
	defer d.locks.lock(v.id)()
	err := d.scoped(ctx, v.id, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE store SET config=jsonb_set(config,'{selling}',to_jsonb($2::boolean)) WHERE id=$1", v.id, site == printsSite)
		return err
	})
	if err != nil {
		return err
	}
	d.changed(v.slug)
	v.site = site
	return nil
}
