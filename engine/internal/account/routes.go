package account

import "net/http"

// Handler answers a route. An error it returns is for httpx.Fail.
type Handler = func(http.ResponseWriter, *http.Request) error

// Routes names every route of the package, for the server to mount.
func (s *Service) Routes() map[string]Handler {
	return map[string]Handler{
		"POST /v1/shop/auth/register":                        s.Register,
		"POST /v1/shop/auth/login":                           s.Login,
		"POST /v1/shop/auth/resend-verification":             s.ResendVerification,
		"POST /v1/shop/auth/google":                          s.Google,
		"POST /v1/shop/auth/apple":                           s.Apple,
		"POST /v1/shop/auth/federated/confirm":               s.ConfirmFederated,
		"POST /v1/shop/auth/magic-link/request":              s.RequestMagicLink,
		"POST /v1/shop/auth/magic-link/consume":              s.ConsumeMagicLink,
		"POST /v1/shop/auth/magic-link/consume-code":         s.ConsumeMagicCode,
		"GET /v1/shop/auth/me":                               s.Me,
		"GET /v1/shop/auth/check-email":                      s.CheckEmail,
		"POST /v1/shop/auth/logout":                          s.Logout,
		"POST /v1/shop/auth/forgot-password":                 s.ForgotPassword,
		"POST /v1/shop/auth/reset-password":                  s.ResetPassword,
		"POST /v1/shop/auth/verify-email":                    s.VerifyEmail,
		"POST /v1/shop/auth/request-email-change":            s.RequestEmailChange,
		"POST /v1/shop/auth/verify-email-change":             s.VerifyEmailChange,
		"POST /v1/shop/auth/passkey/login/options":           s.PasskeyLoginOptions,
		"POST /v1/shop/auth/passkey/login/verify":            s.PasskeyLogin,
		"POST /v1/shop/auth/passkey/grant/password":          s.PasskeyGrantByPassword,
		"POST /v1/shop/auth/passkey/manage/options":          s.PasskeyManageOptions,
		"POST /v1/shop/auth/passkey/manage/verify":           s.PasskeyManage,
		"POST /v1/shop/auth/passkey/grant/request":           s.PasskeyRequestLink,
		"POST /v1/shop/auth/passkey/grant/confirm":           s.PasskeyConfirmLink,
		"POST /v1/shop/auth/passkey/register/options":        s.PasskeyRegisterOptions,
		"POST /v1/shop/auth/passkey/register/verify":         s.PasskeyRegister,
		"GET /v1/shop/account/passkeys":                      s.Passkeys,
		"DELETE /v1/shop/account/passkeys/{id}":              s.DeletePasskey,
		"GET /v1/shop/account/address-drafts":                s.Drafts,
		"POST /v1/shop/account/address-drafts/{id}/complete": s.CompleteDraft,
		"DELETE /v1/shop/account/address-drafts/{id}":        s.DeleteDraft,
		"GET /v1/shop/account/orders":                        s.Orders,
		"GET /v1/shop/account/orders/{code}":                 s.Order,
		"GET /v1/shop/account/orders/{code}/returns":         s.Returns,
		"POST /v1/shop/account/orders/{code}/returns":        s.RequestReturn,
		"GET /v1/shop/account/licenses":                      s.Licenses,
		"GET /v1/shop/account/addresses":                     s.Addresses,
		"POST /v1/shop/account/addresses":                    s.AddAddress,
		"PATCH /v1/shop/account/addresses/{id}":              s.UpdateAddress,
		"DELETE /v1/shop/account/addresses/{id}":             s.DeleteAddress,
		"PATCH /v1/shop/account/me":                          s.UpdateProfile,
		"POST /v1/shop/account/password":                     s.ChangePassword,
		"POST /v1/shop/account/apple":                        s.LinkApple,
		"GET /v1/shop/account/export":                        s.Export,
		"DELETE /v1/shop/account":                            s.Erase,
		"GET /v1/shop/account/loyalty":                       s.Points,
		"PUT /v1/shop/account/birthday":                      s.SetBirthday,
	}
}
