package adminsystem

import (
	"context"

	accountmail "github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// CanaryMail renders one of the four fixture mails for a store and queues it, as Canary.Email.
func CanaryMail(cfg effects.Config) (func(ctx context.Context, tx *tenancy.Tx, store CanaryStore, to, kind string) (string, error), error) {
	mails, err := effects.New(cfg)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx *tenancy.Tx, store CanaryStore, to, kind string) (string, error) {
		var m effects.Email
		switch kind {
		case "order_confirmation":
			m = mails.CanaryOrderConfirmation(store.Name, store.Config, store.Currency, to)
		case "shipping_notification":
			m = mails.CanaryShipping(store.Name, store.Config, to)
		case "trial_license_key":
			m = mails.TrialKeyMail(store.Name, store.Config, "", to, "CANARY-FIXTURE-KEY-0000", 14)
		default: // password_reset: the route's schema names no fifth kind
			from := accountmail.ForStore(cfg, store.Name, store.Config)
			m = effects.Email{Kind: kind, Recipient: to, From: from.From, Message: from.PasswordReset(from.StorefrontURL+"/reset-password?token=canary-fixture", 1)}
		}
		return effects.EnqueueCanary(ctx, tx, m)
	}, nil
}
