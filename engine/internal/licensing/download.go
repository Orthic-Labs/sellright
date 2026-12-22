package licensing

import (
	"crypto/hmac"
	"crypto/sha256"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// linkSeconds is how long a download link works. The link is the whole permission, so a leaked one must die quickly.
const linkSeconds = 900

// linkSignature binds a link to its store, artifact, release and end. release "" is a link from before links named a
// release; the prefix keeps the two texts apart.
func linkSignature(secret, store, artifact, release string, expires float64) string {
	exp := jsval.Number(expires)
	text := store + ":" + artifact + ":" + exp
	if release != "" {
		text = "v2|" + store + "|" + artifact + "|" + release + "|" + exp
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(text))
	return b64(mac.Sum(nil))
}

func signedLink(secret, store, artifact, release string, now time.Time) string {
	expires := float64(unix(now) + linkSeconds)
	link := "/v1/dl/" + jsval.EncodeComponent(artifact) + "?store=" + url.QueryEscape(store) + "&exp=" + jsval.Number(expires) + "&sig=" + linkSignature(secret, store, artifact, release, expires)
	if release != "" {
		link += "&rel=" + url.QueryEscape(release)
	}
	return link
}

func linkValid(secret, store, artifact, release string, expires float64, signature string, now time.Time) bool {
	if secret == "" || math.IsNaN(expires) || math.IsInf(expires, 0) || expires*1000 < float64(now.UnixMilli()) {
		return false
	}
	return hmac.Equal([]byte(signature), []byte(linkSignature(secret, store, artifact, release, expires)))
}

// redirectAllowed limits a redirect to the operator's own storage hosts. Staff type the address of an artifact, and a
// link from the shop's domain must not lead to a stranger's file.
func redirectAllowed(raw, allowlist string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(raw, "\\\t\r\n") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, suffix := range strings.Split(allowlist, ",") {
		if suffix = jsnum.Lower(jsnum.Trim(suffix)); suffix != "" && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
			return true
		}
	}
	return false
}
