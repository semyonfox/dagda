package main

import (
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func TestFirstPartyFileFillsGapsOnly(t *testing.T) {
	reseller := &pricing.Model{ID: "claude-mythos-5-2", Rates: []pricing.Rate{{In: 1, Out: 1, Source: "reseller"}}}
	upstream := &pricing.Model{ID: "claude-mythos-5-1", FirstParty: true, Rates: []pricing.Rate{{In: 9, Out: 45, Source: "anthropic"}}}
	ds := &dataset{
		Models:  map[string]*pricing.Model{"claude-mythos-5-2": reseller, "claude-mythos-5-1": upstream},
		Aliases: map[string]string{"claude-mythos-5-2-fast": "something-else"},
	}
	applyFirstParty(ds, map[string]bool{"claude-mythos-5-1": true})

	if r := ds.Models["claude-mythos-5-2"].Rates[0]; r.In != 8 || r.Out != 40 || r.CacheRead != 0.2 || r.CacheWrite != 10 || r.CacheWrite1h != 16 {
		t.Errorf("mythos 5.2 = %+v, want the Anthropic list rate 8/40, 0.20 read, 10 and 16 writes", r)
	}
	if ds.Models["claude-mythos-5-1"] != upstream {
		t.Error("hand-checked rate replaced an upstream first-party one")
	}
	if _, ok := ds.Aliases["claude-mythos-5-2-fast"]; ok {
		t.Error("an alias still shadows a hand-checked model")
	}
}

// Anthropic's release notes put the Sonnet 5.5 launch on 28 September and its
// cache-read cut on 7 October. The sync saw each a day later.
func TestVendorDatesReplaceObservedOnes(t *testing.T) {
	m := &pricing.Model{Rates: []pricing.Rate{rateOn("2026-09-29", 2), rateOn("2026-10-08", 2), rateOn("2026-12-02", 1)}}
	if err := redate(m, []pricing.Date{pricing.MustParseDate("2026-09-28"), pricing.MustParseDate("2026-10-07")}); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(fromDates(m), " "), "2026-09-28@2 2026-10-07@2 2026-12-02@1"; got != want {
		t.Fatalf("rates = %s, want %s", got, want)
	}
	late := &pricing.Model{Rates: []pricing.Rate{rateOn("2026-09-29", 2), rateOn("2026-10-08", 2)}}
	if err := redate(late, []pricing.Date{pricing.MustParseDate("2026-10-09")}); err == nil {
		t.Fatal("a vendor date after the next rate was accepted")
	}
}

func TestFirstPartyDatesCoverVendorSeries(t *testing.T) {
	sonnet := func() *pricing.Model {
		return &pricing.Model{ID: "claude-sonnet-5-5", FirstParty: true, Rates: []pricing.Rate{
			{From: pricing.MustParseDate("2026-09-29"), In: 2, Out: 10, CacheRead: 0.2, Source: "anthropic"},
			{From: pricing.MustParseDate("2026-10-08"), In: 2, Out: 10, CacheRead: 0.1, Source: "anthropic"},
		}}
	}
	ds := &dataset{Models: map[string]*pricing.Model{}, ByProvider: map[string]*pricing.Model{}, Aliases: map[string]string{}}
	for id, dates := range map[string][]string{
		"claude-opus-5": {"2026-08-01"}, "claude-fable-5-1": {"2026-09-07"}, "claude-opus-5-5": {"2026-09-23"},
		"claude-haiku-5-5": {"2026-10-08"}, "claude-fable-5-2": {"2026-11-10"},
	} {
		ds.Models[id] = &pricing.Model{ID: id, Rates: []pricing.Rate{{From: pricing.MustParseDate(dates[0]), In: 1, Out: 1, Source: "anthropic"}}}
	}
	ds.Models["claude-sonnet-5-5"] = sonnet()
	ds.ByProvider["anthropic\x00claude-sonnet-5-5"] = sonnet()
	applyFirstParty(ds, map[string]bool{})

	for _, m := range []*pricing.Model{ds.Models["claude-sonnet-5-5"], ds.ByProvider["anthropic\x00claude-sonnet-5-5"]} {
		if got, want := strings.Join(fromDates(m), " "), "2026-09-28@2 2026-10-07@2"; got != want {
			t.Errorf("sonnet 5.5 = %s, want %s", got, want)
		}
	}
	if got := ds.Models["claude-fable-5-2"].Rates[0].From; got != pricing.MustParseDate("2026-11-09") {
		t.Errorf("fable 5.2 from %s, want its 9 November launch", got)
	}
}

func TestSyncKeepsPublishedPromotionAndPeakRates(t *testing.T) {
	day := pricing.MustParseDate("2026-12-29")
	feed := func() *dataset {
		return build(map[string]mdProvider{
			"google":   {Models: map[string]mdModel{"gemini-3.8-flash": {Cost: &mdCost{Input: ptr(1.50), Output: ptr(7.50)}}}},
			"deepseek": {Models: map[string]mdModel{"deepseek-flash": {Cost: &mdCost{Input: ptr(0.15), Output: ptr(0.60)}}}},
		}, day)
	}
	first, second := feed(), feed()
	sync(nil, first, day)
	sync(first, second, day)
	for _, m := range []*pricing.Model{second.Models["gemini-3.8-flash"], second.ByProvider["google\x00gemini-3.8-flash"]} {
		if got := strings.Join(fromDates(m), " "); got != "2026-09-02@0.75 2027-01-01@1.5" {
			t.Errorf("Flash prices = %s", got)
		}
	}
	for _, m := range []*pricing.Model{second.Models["deepseek-flash"], second.ByProvider["deepseek\x00deepseek-flash"]} {
		r := m.Rates[0]
		if r.In != 0.30 || r.OffPeak == nil || r.OffPeak.In != 0.15 || len(second.Schedules[r.Schedule].Windows) != 2 {
			t.Errorf("DeepSeek prices = %+v", r)
		}
	}
	// a delayed update must not reinstate the old write price
	late := pricing.MustParseDate("2027-01-13")
	for _, input := range []float64{3, 3.50} {
		stale := build(map[string]mdProvider{"google": {Models: map[string]mdModel{
			"gemini-4-neon": {Cost: &mdCost{Input: ptr(input), Output: ptr(15), CacheRead: ptr(0.15)}},
		}}}, late)
		sync(second, stale, late)
		history := stale.Models["gemini-4-neon"].Rates
		last := history[len(history)-1]
		if last.In != input || input == 3 && last.CacheWrite != 3.75 {
			t.Errorf("feed at %v produced %+v", input, last)
		}
	}
}

func TestScheduleChangesAreDated(t *testing.T) {
	old := pricing.Rate{From: pricing.MustParseDate("2026-10-01"), In: 1, Out: 2, Schedule: "weekdays", OffPeak: &pricing.OffPeakRate{In: 0.5}}
	for _, fresh := range []pricing.Rate{
		{In: 1, Out: 2, Schedule: "weekdays", OffPeak: &pricing.OffPeakRate{In: 0.25}},
		{In: 1, Out: 2, Schedule: "daily", OffPeak: &pricing.OffPeakRate{In: 0.5}},
		{In: 0.5, Out: 1},
	} {
		prev := &dataset{Models: map[string]*pricing.Model{"m": {Rates: []pricing.Rate{old}}}}
		next := &dataset{Models: map[string]*pricing.Model{"m": {Rates: []pricing.Rate{fresh}}}}
		merge(prev, next, pricing.MustParseDate("2026-10-12"))
		want := "2026-10-01@1 2026-10-12@1"
		if fresh.Schedule == "" {
			want = "2026-10-01@1"
		}
		if got := strings.Join(fromDates(next.Models["m"]), " "); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestDatedClaudeSnapshotUsesFirstPartyBase(t *testing.T) {
	providers := map[string]mdProvider{
		"anthropic": {Models: map[string]mdModel{
			"claude-sonnet-4":           {Cost: &mdCost{Input: ptr(3), Output: ptr(15), CacheRead: ptr(0.3)}},
			"claude-haiku-4-5":          {Cost: &mdCost{Input: ptr(1), Output: ptr(5), CacheRead: ptr(0.1)}},
			"claude-haiku-4-5-20251001": {Cost: &mdCost{Input: ptr(1), Output: ptr(5), CacheRead: ptr(0.1)}},
		}},
		"abacus": {Models: map[string]mdModel{"claude-sonnet-4-20250514": {Cost: &mdCost{Input: ptr(3), Output: ptr(15)}}}},
	}
	ds := build(providers, pricing.MustParseDate("2026-11-10"))
	if got := ds.Aliases["claude-sonnet-4-20250514"]; got != "claude-sonnet-4" {
		t.Fatalf("reseller-only snapshot aliased to %q, want claude-sonnet-4", got)
	}
	if got, ok := ds.Aliases["claude-haiku-4-5-20251001"]; ok {
		t.Fatalf("first-party snapshot aliased to %q", got)
	}
}
