package shopper

import "net/http"

// Handler answers a route. An error it returns is for httpx.Fail.
type Handler = func(http.ResponseWriter, *http.Request) error

// Routes names every route of the package, for the server to mount. The landing pages of the mailed links are package
// content's. The admin routes expect the admin middleware in front of them.
func (s *Service) Routes() map[string]Handler {
	return map[string]Handler{
		"POST /v1/shop/contact":                            s.Contact,
		"GET /v1/shop/contact/confirm":                     s.ConfirmContact,
		"GET /v1/shop/contact/confirm-legacy":              s.ConfirmLegacyContact,
		"POST /v1/shop/newsletter-signup":                  s.Subscribe,
		"POST /v1/shop/subscriber/confirm/{token}":         s.ConfirmSubscription,
		"POST /v1/shop/subscriber/unsubscribe/{token}":     s.Unsubscribe,
		"POST /v1/shop/restock-request":                    s.RequestRestock,
		"POST /v1/shop/restock-request/cancel/{token}":     s.CancelRestock,
		"GET /v1/shop/track":                               s.Track,
		"GET /v1/shop/gift-card/{code}":                    s.GiftCard,
		"POST /v1/shop/sheerid/start":                      s.StartVerification,
		"GET /v1/shop/sheerid/status":                      s.VerificationStatus,
		"POST /v1/webhooks/sheerid/{storeId}":              s.SheerIDWebhook,
		"GET /v1/admin/sheerid/config":                     s.SheerIDConfig,
		"PATCH /v1/admin/sheerid/config":                   s.SetSheerIDConfig,
		"GET /v1/admin/sheerid/verifications":              s.Verifications,
		"POST /v1/admin/sheerid/revoke":                    s.RevokeVerification,
		"GET /v1/admin/customers/{id}/verification":        s.CustomerVerification,
		"POST /v1/admin/customers/{id}/verification/clear": s.ClearVerification,
	}
}
