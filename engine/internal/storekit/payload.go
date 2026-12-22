package storekit

import (
	"bytes"
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Apple's library refuses a payload whose known fields have the wrong JSON type, before it looks at the signature. A
// field may be missing, never null. The tables below are its models; a field they do not list is ignored, so a new one
// from Apple breaks nothing.

type kind int

const (
	isText kind = iota
	isNumber
	isFlag
)

type shape struct {
	fields   map[string]kind
	objects  map[string]*shape
	lists    map[string]*shape
	required []string
	longest  map[string]int // texts with a length limit, in UTF-16 units
	periods  []string       // numbers from 1 to 12
}

func texts(names ...string) map[string]kind {
	m := map[string]kind{}
	for _, n := range names {
		m[n] = isText
	}
	return m
}

func with(m map[string]kind, k kind, names ...string) map[string]kind {
	for _, n := range names {
		m[n] = k
	}
	return m
}

func transactionShape() *shape {
	refund := &shape{fields: with(texts("refundReason", "refundType"), isNumber, "refundAmount", "refundDate")}
	offer := &shape{fields: with(texts("period", "reason"), isNumber, "price", "periodCount"), required: []string{"period", "periodCount", "price", "reason"}, periods: []string{"periodCount"}}
	item := &shape{fields: with(texts("SKU", "description", "displayName"), isNumber, "price", "revocationDate"), objects: map[string]*shape{"offer": offer}, lists: map[string]*shape{"refunds": refund}}
	commerce := &shape{fields: with(texts("period", "requestReferenceId", "taxCode", "taxRate"), isNumber, "estimatedTax", "taxExclusivePrice"),
		objects: map[string]*shape{"descriptors": {fields: texts("description", "displayName"), required: []string{"description", "displayName"},
			longest: map[string]int{"description": 45, "displayName": 30}}}, lists: map[string]*shape{"items": item}}
	return &shape{
		fields: with(with(texts("originalTransactionId", "transactionId", "webOrderLineItemId", "bundleId", "productId", "subscriptionGroupIdentifier", "type", "appAccountToken", "inAppOwnershipType",
			"offerIdentifier", "environment", "storefront", "storefrontId", "transactionReason", "currency", "offerDiscountType", "appTransactionId", "offerPeriod", "revocationType", "billingPlanType"),
			isNumber, "purchaseDate", "originalPurchaseDate", "expiresDate", "quantity", "signedDate", "revocationReason", "revocationDate", "offerType", "price", "revocationPercentage"), isFlag, "isUpgraded"),
		objects: map[string]*shape{"advancedCommerceInfo": commerce,
			"commitmentInfo": {fields: with(texts(), isNumber, "billingPeriodNumber", "commitmentExpiresDate", "commitmentPrice", "totalBillingPeriods"), periods: []string{"billingPeriodNumber"}}},
	}
}

func notificationShape() *shape {
	app := &shape{fields: with(texts("bundleId", "environment", "signedAppTransactionInfo"), isNumber, "appAppleId")}
	return &shape{
		fields: with(texts("notificationType", "subtype", "notificationUUID", "version"), isNumber, "signedDate"),
		objects: map[string]*shape{
			"data":                  {fields: with(texts("environment", "bundleId", "bundleVersion", "signedTransactionInfo", "signedRenewalInfo", "consumptionRequestReason"), isNumber, "appAppleId", "status")},
			"summary":               {fields: with(texts("environment", "bundleId", "productId", "requestIdentifier"), isNumber, "appAppleId", "succeededCount", "failedCount")},
			"externalPurchaseToken": {fields: with(texts("externalPurchaseId", "bundleId"), isNumber, "tokenCreationDate", "appAppleId")},
			"appData":               app,
		},
	}
}

func (k kind) of(raw json.RawMessage) bool {
	switch c := raw[0]; k {
	case isText:
		return c == '"'
	case isNumber:
		return c == '-' || c >= '0' && c <= '9'
	default:
		return c == 't' || c == 'f'
	}
}

// fits checks raw against the shape. crashed is true where the library trips over a null instead of refusing it; its
// caller then reports a bad signature, not a malformed payload.
func (s *shape) fits(raw json.RawMessage) (ok, crashed bool) {
	raw = bytes.TrimSpace(raw)
	if string(raw) == "null" {
		return false, true
	}
	fields := object(raw)
	for _, n := range s.required {
		if fields[n] == nil {
			return false, false
		}
	}
	for n, k := range s.fields {
		if v := bytes.TrimSpace(fields[n]); len(v) > 0 && !k.of(v) {
			return false, false
		}
	}
	for n, most := range s.longest {
		if jsnum.Len(textOf(fields[n])) > most {
			return false, false
		}
	}
	for _, n := range s.periods {
		if v := numberOf(fields[n]); v != nil && (*v < 1 || *v > 12) {
			return false, false
		}
	}
	for n, inner := range s.objects {
		if v, present := fields[n]; present {
			if ok, crashed := inner.fits(v); !ok {
				return false, crashed
			}
		}
	}
	for n, inner := range s.lists {
		v, present := fields[n]
		if !present {
			continue
		}
		var items []json.RawMessage
		if json.Unmarshal(v, &items) != nil || items == nil {
			return false, false
		}
		for _, i := range items {
			if ok, crashed := inner.fits(i); !ok {
				return false, crashed
			}
		}
	}
	return true, false
}

// object reads anything that is not an object as one without fields.
func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	return m
}

func textOf(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func numberOf(raw json.RawMessage) *float64 {
	var f *float64
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return f
}
