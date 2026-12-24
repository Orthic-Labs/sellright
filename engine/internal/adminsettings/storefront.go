package adminsettings

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/weburl"
)

// storefront is where a store's shop is. Without a URL there is none that this store can be sure of, and Reason says why.
type storefront struct {
	Kind   string // none, external, or bundled: served by this installation
	URL    string
	Reason string // not_configured, admin_address or other_store
}

const (
	noAddress    = "not_configured"
	adminAddress = "admin_address"
	otherStore   = "other_store"
)

func (f storefront) view() obj {
	var address, reason any
	if f.URL != "" {
		address = f.URL
	}
	if f.Reason != "" {
		reason = f.Reason
	}
	return obj{kv("kind", f.Kind), kv("url", address), kv("reason", reason)}
}

// within reports whether address is base or lies below it.
func within(address, base string) bool {
	return base != "" && (address == base || strings.HasPrefix(address, base+"/"))
}

// storefrontOf finds the shop of the call's store. The installation's STOREFRONT_URL belongs to one shop, so only a store that is
// alone takes it; an installation without a storefront has the admin's address there. Neither may pass for this store's shop.
func (s *Service) storefrontOf(c *call, cfg obj) (storefront, error) {
	address, ok := weburl.Storefront(adminreq.TextAt(cfg, "storefrontUrl"))
	own, _ := adminreq.Value(cfg, "hostnames").([]any)
	var others []string
	alone := false
	if err := c.Tx(func(ctx context.Context, tx *tenancy.Tx) error {
		more, err := adminreq.Exists(ctx, tx, "select 1 from store where id <> $1 limit 1", tx.StoreID())
		if err != nil {
			return err
		}
		alone = !more
		others, err = hostsOfOthers(ctx, tx)
		return err
	}); err != nil {
		return storefront{}, err
	}
	if !ok && alone {
		address, ok = weburl.Storefront(s.StorefrontURL)
	}
	if !ok {
		return storefront{Kind: "none", Reason: noAddress}, nil
	}
	if admin, known := weburl.Storefront(s.AdminURL); known && within(address, admin) {
		return storefront{Kind: "none", Reason: adminAddress}, nil
	}
	host := ""
	if u, err := url.Parse(address); err == nil {
		host = jsnum.Lower(u.Hostname())
	}
	covers := func(names []string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return overlap(host, jsnum.Lower(jsnum.Trim(n))) })
	}
	if !covers(adminreq.Texts(own)) && covers(others) {
		return storefront{Kind: "none", Reason: otherStore}, nil
	}
	if slices.ContainsFunc(strings.Split(s.StorefrontDomains, ","), func(n string) bool { return strings.EqualFold(strings.TrimSpace(n), host) }) {
		return storefront{Kind: "bundled", URL: address}, nil
	}
	return storefront{Kind: "external", URL: address}, nil
}
