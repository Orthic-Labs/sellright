package money

import "time"

// GiftCard is a card as the caller loaded and locked it.
type GiftCard struct {
	Balance   int64      `json:"balance"`
	Enabled   bool       `json:"enabled"`
	ExpiresAt *time.Time `json:"expiresAt"`
}

type GiftCardApplication struct {
	Applicable   bool   `json:"applicable"`
	Reason       string `json:"reason,omitempty"` // disabled | expired | empty | insufficient_balance
	Applied      int64  `json:"applied"`
	RemainingDue int64  `json:"remainingDue"`
	NewBalance   int64  `json:"newBalance"`
}

// ApplyGiftCard pays amountDue from a card. A card is a tender, not a discount, and it pays all or nothing: a refund of
// part card, part gateway cannot be made atomic yet, so a card that does not cover the full amount is left untouched.
func ApplyGiftCard(card GiftCard, amountDue int64, now time.Time) GiftCardApplication {
	due := max(0, amountDue)
	refused := func(reason string) GiftCardApplication {
		return GiftCardApplication{Reason: reason, RemainingDue: due, NewBalance: card.Balance}
	}
	switch {
	case !card.Enabled:
		return refused("disabled")
	case card.ExpiresAt != nil && card.ExpiresAt.UnixMilli() <= now.UnixMilli(): // milliseconds, as JavaScript dates hold
		return refused("expired")
	case card.Balance <= 0:
		return refused("empty")
	case card.Balance < due:
		return refused("insufficient_balance")
	}
	return GiftCardApplication{Applicable: due > 0, Applied: due, NewBalance: card.Balance - due}
}
