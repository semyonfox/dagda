package plans

import (
	"math"
	"reflect"
	"testing"
)

func TestPaymentsKeepCurrenciesRefundsAndDatesSeparate(t *testing.T) {
	first := Payment{ID: "one", Provider: "A", Agent: "claude", Date: "2025-12-31", Currency: "EUR", AmountMinor: 1200}
	rows := []Payment{first,
		{ID: "two", Provider: "A", Agent: "claude", Date: "2026-01-01", Currency: "EUR", AmountMinor: -250},
		{ID: "three", Provider: "B", Date: "2026-01-01", Currency: "USD", AmountMinor: 399}, first,
	}
	got, err := SummarizePayments(rows, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []PaymentCurrencyTotal{{Currency: "EUR", AmountMinor: 950, Payments: 2}, {Currency: "USD", AmountMinor: 399, Payments: 1}}
	if !reflect.DeepEqual(got.Totals, want) || got.DuplicatesDropped != 1 {
		t.Fatalf("got %+v, want separate currencies and one duplicate", got)
	}
	wantProviders := []PaymentProviderTotal{
		{Provider: "A", Currency: "EUR", AmountMinor: 950, Payments: 2},
		{Provider: "B", Currency: "USD", AmountMinor: 399, Payments: 1},
	}
	if !reflect.DeepEqual(got.ByProvider, wantProviders) {
		t.Fatalf("provider totals = %+v, want %+v", got.ByProvider, wantProviders)
	}
	filtered, err := SummarizePayments(rows, "2026-01-01", "2026-01-01", []string{"CLAUDE"})
	if err != nil || len(filtered.Totals) != 1 || filtered.Totals[0].AmountMinor != -250 {
		t.Fatalf("inclusive date/agent filter: %+v, %v", filtered, err)
	}
}

func TestPaymentsRejectInvalidConflictingAndOverflowingEntries(t *testing.T) {
	valid := Payment{ID: "one", Provider: "A", Date: "2026-01-01", Currency: "EUR", AmountMinor: 100}
	for name, change := range map[string]func(*Payment){
		"date":                  func(p *Payment) { p.Date = "2026-02-30" },
		"currency":              func(p *Payment) { p.Currency = "JPY" },
		"missing id":            func(p *Payment) { p.ID = "" },
		"missing provider":      func(p *Payment) { p.Provider = "" },
		"conflicting duplicate": func(p *Payment) { p.AmountMinor++ },
	} {
		t.Run(name, func(t *testing.T) {
			bad := valid
			change(&bad)
			got, err := SummarizePayments([]Payment{valid, bad}, "", "", nil)
			if err == nil || len(got.Totals) != 0 {
				t.Fatalf("partial totals: %+v, %v", got, err)
			}
		})
	}
	for _, amount := range []int64{math.MaxInt64, math.MinInt64} {
		one, two := valid, valid
		one.AmountMinor = amount
		two.ID = "two"
		if amount < 0 {
			two.AmountMinor = -1
		}
		if _, err := SummarizePayments([]Payment{one, two}, "", "", nil); err == nil {
			t.Fatal("accepted overflowing total")
		}
	}
}
