package orderedit

import (
	"context"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// AddressSave replaces one address of an order. Another shipping country changes the tax, so that needs an edit.
type AddressSave struct {
	StoreID, Code, Actor, Kind string // Kind is shipping or billing
	Address                    *Address
	SaveToBook                 bool
	Reason                     *string
}

type AddressSaved struct {
	Code        string   `json:"code"`
	Kind        string   `json:"kind"`
	Address     *Address `json:"address"`
	Changed     bool     `json:"changed"`
	SavedToBook bool     `json:"savedToAddressBook"`
}

func (s *Service) SaveAddress(ctx context.Context, in AddressSave) (*AddressSaved, error) {
	out := &AddressSaved{Code: in.Code, Kind: in.Kind, Address: in.Address}
	err := s.DB.WithStore(ctx, in.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		o, err := loadOrder(ctx, tx, "t.code", in.Code, true)
		if err != nil {
			return err
		}
		if o == nil || o.DeletedAt != nil {
			return refuse(http.StatusNotFound, "ORDER_NOT_FOUND", "order not found")
		}
		if err := importedRefusal(&o.meta, false); err != nil {
			return err
		}
		if pending, err := orderstate.HasPendingEdit(ctx, tx, o.ID); err != nil {
			return err
		} else if pending {
			return conflict("ORDER_EDIT_PENDING", "Resolve the prepared order edit before changing its economics.")
		}
		if err := editable(o.State, []Op{{Kind: opAddress}}); err != nil {
			return err
		}
		stored, update := o.BillingAddress, `UPDATE "order" SET billing_address = $3::text::jsonb, updated_at = $4 WHERE store_id = $1 AND id = $2`
		if in.Kind == "shipping" {
			stored, update = o.ShippingAddress, `UPDATE "order" SET shipping_address = $3::text::jsonb, updated_at = $4 WHERE store_id = $1 AND id = $2`
		}
		before := readAddress(stored)
		if in.Kind == "shipping" && countryOf(before) != countryOf(in.Address) {
			if orderstate.ReconciliationRequired(o.Metadata) {
				return unreconciled()
			}
			return conflict("COUNTRY_CHANGE_REQUIRES_EDIT", "changing the shipping country changes tax and shipping — use the order edit preview", "requiresPreview", true)
		}
		out.Changed = !sameAddress(before, in.Address)
		address, err := jsonx.Marshal(in.Address)
		if err != nil {
			return err
		}
		if out.Changed {
			if _, err := tx.Exec(ctx, update, tx.StoreID(), o.ID, string(address), effects.Now()); err != nil {
				return err
			}
		}
		if in.SaveToBook {
			if out.SavedToBook, err = saveToBook(ctx, tx, o.CustomerID, in.Address); err != nil {
				return err
			}
		}
		if !out.Changed {
			return nil
		}
		side := func(a *Address) (string, error) {
			b, err := jsonx.Marshal(map[string]any{"addresses": map[string]*Address{in.Kind: a}})
			return string(b), err
		}
		was, err := side(before)
		if err != nil {
			return err
		}
		is, err := side(in.Address)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO order_edit (store_id, order_id, before, after, balance, reason, actor) VALUES ($1, $2, $3::text::jsonb, $4::text::jsonb, 0, $5, $6)",
			tx.StoreID(), o.ID, was, is, in.Reason, in.Actor); err != nil {
			return err
		}
		if err := audit(ctx, tx, in.Actor, o.ID, "edit_address", o.State, o.State, map[string]any{"kind": in.Kind, "before": before, "after": in.Address, "reason": in.Reason, "savedToAddressBook": out.SavedToBook}); err != nil {
			return err
		}
		return events.Emit(ctx, tx, "order.updated", map[string]any{"code": o.Code, "address": in.Kind, "currency": o.Currency, "reason": in.Reason})
	})
	return out, err
}
