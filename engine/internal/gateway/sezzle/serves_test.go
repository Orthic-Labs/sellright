package sezzle

import (
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
)

func TestServes(t *testing.T) {
	for _, c := range []struct {
		address, currency string
		mode              gateway.Mode
		ok                bool
	}{
		{"https://shop.example", "USD", gateway.Live, true}, {"https://shop.example/path", "USD", gateway.Live, true}, {"http://localhost:4100", "USD", gateway.Test, true},
		{"http://localhost:4100", "USD", gateway.Live, false}, {"http://shop.example", "USD", gateway.Test, false}, {"", "USD", gateway.Live, false},
		{"shop.example", "USD", gateway.Live, false}, {"https://shop.example", "EUR", gateway.Live, false}, {"https://shop.example", "", gateway.Test, false},
	} {
		if err := Serves(c.address, c.currency, c.mode); (err == nil) != c.ok {
			t.Errorf("%q %q %s: %v", c.address, c.currency, c.mode, err)
		}
	}
}
