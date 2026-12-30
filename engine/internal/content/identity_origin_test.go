package content

import (
	"encoding/json"
	"testing"
)

func TestSiteOriginFollowsTheStoresOwnAddress(t *testing.T) {
	for config, want := range map[string]string{
		`{}`: "https://localhost",
		`{"storefrontUrl":"https://shop.example.com/"}`:                                                   "https://shop.example.com",
		`{"storefrontUrl":"https://a.example.com","identity":{"domain":"b.example.com"}}`:                 "https://b.example.com",
		`{"storefrontUrl":"https://a.example.com","identity":{"siteOrigin":"https://www.b.example.com"}}`: "https://www.b.example.com",
		`{"storefrontUrl":"https://user:pw@shop.example.com:8443/en/?a=b"}`:                               "https://shop.example.com:8443",
		`{"storefrontUrl":"javascript:alert(1)"}`:                                                         "https://localhost",
	} {
		if got := identityFor(&Store{Config: json.RawMessage(config)}).SiteOrigin; got != want {
			t.Errorf("%s: %q, want %q", config, got, want)
		}
	}
}
