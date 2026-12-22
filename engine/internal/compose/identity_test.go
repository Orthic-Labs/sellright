package compose

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A target that answers with a redirect is not followed: the bearer and the client secret go where the settings say.
func TestHubClientFollowsNoRedirect(t *testing.T) {
	var followed atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer elsewhere.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		target := httptest.NewServer(http.RedirectHandler(elsewhere.URL, status))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer synthetic")
		res, err := hubClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		target.Close()
		if res.StatusCode != status {
			t.Fatalf("status %d answered as %d", status, res.StatusCode)
		}
	}
	if n := followed.Load(); n != 0 {
		t.Fatalf("followed %d redirects", n)
	}
}
