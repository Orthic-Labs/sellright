package orderedit

import "testing"

func TestOnlyPeopleChangeEntitlements(t *testing.T) {
	text := func(s string) *string { return &s }
	variants := map[string]*Variant{
		"mug":          {ID: "mug", FulfillmentType: "physical"},
		"licence":      {ID: "licence", FulfillmentType: "license", AppKey: text("app")},
		"subscription": {ID: "subscription", FulfillmentType: "physical", StripePriceID: text("price_1")},
	}
	line := func(before, after string, was, is int64) *workingLine {
		l := &workingLine{VariantID: text(after), Quantity: is}
		if before != "" {
			l.Original = &originalLine{VariantID: text(before), Quantity: was}
		}
		return l
	}
	for name, c := range map[string]struct {
		line *workingLine
		want bool
	}{
		"goods resized":           {line("mug", "mug", 2, 1), false},
		"licence left as it is":   {line("licence", "licence", 1, 1), false},
		"licence resized":         {line("licence", "licence", 1, 2), true},
		"licence swapped away":    {line("licence", "mug", 1, 1), true},
		"goods swapped into one":  {line("mug", "licence", 1, 1), true},
		"licence added":           {line("", "licence", 0, 1), true},
		"subscription added":      {line("", "subscription", 0, 1), true},
		"goods added":             {line("", "mug", 0, 1), false},
		"added and taken off":     {line("", "licence", 0, 0), false},
		"variant no longer known": {line("gone", "gone", 2, 1), true},
	} {
		if got := changesEntitlements([]*workingLine{c.line}, variants); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestEditRefundsNameTheirLines(t *testing.T) {
	units := []removedUnit{{OrderLineID: "b", Quantity: 1, Amount: 300}, {OrderLineID: "a", Quantity: 2, Amount: 500}, {OrderLineID: "c", Quantity: 1, Amount: 100}}
	got := editLines(units, 650)
	if len(got) != 3 || got[0].OrderLineID != "a" || got[0].Amount != 500 || got[1].Amount != 150 || got[2].Amount != 0 {
		t.Fatalf("got %+v", got)
	}
}
