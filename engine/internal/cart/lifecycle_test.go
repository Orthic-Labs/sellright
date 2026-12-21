package cart

import (
	"encoding/json"
	"testing"
	"time"
)

// The cases of packages/api/src/cart/ttl.test.ts. The expiry is also covered by the scenarios, whose stores set ttlDays.
func TestLifecycle(t *testing.T) {
	one := 1.0
	defaults := Lifecycle{AbandonAfterHours: 4, TTLDays: 1, RetentionDays: &one}
	for config, want := range map[string][3]float64{
		`null`: {4, 1, 1}, `{}`: {4, 1, 1}, `{"cart":{}}`: {4, 1, 1}, `{"cart":[]}`: {4, 1, 1}, ``: {4, 1, 1},
		`{"cart":{"abandonAfterHours":8,"ttlDays":10,"retentionDays":90}}`: {8, 10, 90},
		`{"cart":{"abandonAfterHours":0,"ttlDays":-3,"retentionDays":0}}`:  {4, 1, 1},
		`{"cart":{"ttlDays":0.5,"retentionDays":"30"}}`:                    {4, 0.5, 1},
	} {
		l := defaults.ForStore(json.RawMessage(config))
		if l.AbandonAfterHours != want[0] || l.TTLDays != want[1] || *l.RetentionDays != want[2] {
			t.Errorf("%s: got %v %v %v, want %v", config, l.AbandonAfterHours, l.TTLDays, *l.RetentionDays, want)
		}
	}
	if l := (Lifecycle{TTLDays: 1}).ForStore(json.RawMessage(`{"cart":{"abandonAfterHours":8}}`)); l.RetentionDays != nil {
		t.Error("a deployment that keeps abandoned carts for good must stay so")
	}
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	now := at("2026-06-20T12:00:00Z")
	if got, err := Expiry(at("2026-06-20T00:00:00Z"), 30); err != nil || !got.Equal(at("2026-07-20T00:00:00Z")) {
		t.Error(got, err)
	}
	if _, err := Expiry(now, 1e12); err == nil {
		t.Error("an expiry out of range must fail")
	}
	if !Abandonable(at("2026-06-20T07:00:00Z"), 2, now, 4) || !Abandonable(at("2026-06-20T08:00:00Z"), 2, now, 4) ||
		Abandonable(at("2026-06-20T00:00:00Z"), 0, now, 4) || Abandonable(at("2026-06-20T10:00:00Z"), 3, now, 4) {
		t.Error("abandonable")
	}
}
