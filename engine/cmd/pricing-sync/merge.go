package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func sync(prev, next *dataset, effective pricing.Date) []change {
	upstreamFirstParty := map[string]bool{}
	for id, m := range next.Models {
		if !m.FirstParty {
			continue
		}
		upstreamFirstParty[id] = true
		// the sync only ever dates a rate today, so a later one came from
		// firstparty.json and stops applying once the vendor publishes upstream
		if pm, ok := prevModel(prev, id); ok {
			kept := make([]pricing.Rate, 0, len(pm.Rates))
			for _, r := range pm.Rates {
				if !r.From.After(effective) {
					kept = append(kept, r)
				}
			}
			pm.Rates = kept
		}
	}

	changes := merge(prev, next, effective)
	handChecked := applyFirstParty(next, upstreamFirstParty)
	// those rates come from firstparty.json, so upstream differing is not news
	kept := changes[:0]
	for _, c := range changes {
		if !handChecked[c.model] {
			kept = append(kept, c)
		}
	}
	return kept
}

func prevModel(prev *dataset, id string) (*pricing.Model, bool) {
	if prev == nil {
		return nil, false
	}
	m, ok := prev.Models[id]
	return m, ok && m != nil
}

type change struct {
	model    string
	kind     string
	from, to string
}

// ADR-0001
func merge(prev, next *dataset, effective pricing.Date) []change {
	var changes []change
	if prev == nil {
		for id := range next.Models {
			changes = append(changes, change{model: id, kind: "new"})
		}
		return changes
	}
	next.Schedules = prev.Schedules
	dropPlanPlaceholders(prev)
	for alias, target := range prev.Aliases {
		// an id that now has its own first-party rate must not stay shadowed
		if m, ok := next.Models[alias]; ok && m.FirstParty {
			continue
		}
		if _, ok := next.Aliases[alias]; !ok {
			if next.Aliases == nil {
				next.Aliases = map[string]string{}
			}
			next.Aliases[alias] = target
		}
	}
	for id, nm := range next.Models {
		pm, ok := prev.Models[id]
		if !ok || len(pm.Rates) == 0 {
			changes = append(changes, change{model: id, kind: "new"})
			continue
		}
		latest, fresh := pm.Rates[len(pm.Rates)-1], nm.Rates[0]
		if mergeRates(pm, nm, effective) {
			changes = append(changes, change{
				model: id, kind: "changed",
				from: fmt.Sprintf("$%.4g/$%.4g", latest.In, latest.Out),
				to:   fmt.Sprintf("$%.4g/$%.4g", fresh.In, fresh.Out),
			})
		}
	}
	// Models that vanished upstream keep their history so old usage stays
	// priced; they simply stop receiving new rates.
	for id, pm := range prev.Models {
		if _, ok := next.Models[id]; !ok {
			next.Models[id] = pm
		}
	}
	if next.ByProvider == nil {
		next.ByProvider = make(map[string]*pricing.Model)
	}
	mergeProviderRates(prev.ByProvider, next.ByProvider, effective)
	for _, models := range []map[string]*pricing.Model{next.Models, next.ByProvider} {
		for _, m := range models {
			collapseSameDay(m)
			dropBlips(m)
		}
	}
	for _, m := range next.Models {
		keepVendorRates(m)
	}
	return changes
}

// dropPlanPlaceholders clears the plan zeros older syncs stored as prices.
func dropPlanPlaceholders(ds *dataset) {
	for _, models := range []map[string]*pricing.Model{ds.Models, ds.ByProvider} {
		for id, m := range models {
			m.Rates = slices.DeleteFunc(m.Rates, planPlaceholder)
			if len(m.Rates) == 0 {
				delete(models, id)
				if m.ID == id {
					maps.DeleteFunc(ds.Aliases, func(_, target string) bool { return target == id })
				}
			}
		}
	}
}

// keepVendorRates drops the reseller quotes that follow a vendor's own price.
// They turn up when a vendor retires a model from the upstream list, which
// doesn't change what the vendor charged for it. A vendor's free card says
// nothing about a price, so a reseller may still follow one.
func keepVendorRates(m *pricing.Model) {
	vendorPriced := false
	m.Rates = slices.DeleteFunc(m.Rates, func(r pricing.Rate) bool {
		tier, _ := rankOf(r.Source)
		if tier == 0 && (r.In > 0 || r.Out > 0) {
			vendorPriced = true
		}
		return vendorPriced && tier != 0
	})
}

func collapseSameDay(m *pricing.Model) {
	out := make([]pricing.Rate, 0, len(m.Rates))
	for _, r := range m.Rates {
		if n := len(out); n > 0 && out[n-1].From == r.From {
			out[n-1] = r
			continue
		}
		out = append(out, r)
	}
	m.Rates = out
}

// resellers can re-quote daily, while observed vendor changes last longer
const blipDays = 3

func dropBlips(m *pricing.Model) {
	for i := 1; i+1 < len(m.Rates); {
		before, blip, after := m.Rates[i-1], m.Rates[i], m.Rates[i+1]
		if sameRate(before, after) && daysBetween(blip.From, after.From) <= blipDays {
			m.Rates = append(m.Rates[:i:i], m.Rates[i+2:]...)
			continue
		}
		i++
	}
}

func daysBetween(a, b pricing.Date) int {
	day := func(d pricing.Date) time.Time { return time.Date(d.Y, time.Month(d.M), d.D, 0, 0, 0, 0, time.UTC) }
	return int(day(b).Sub(day(a)).Hours() / 24)
}

func mergeProviderRates(prev, next map[string]*pricing.Model, effective pricing.Date) {
	for key, nm := range next {
		if pm, ok := prev[key]; ok && len(pm.Rates) > 0 && len(nm.Rates) > 0 {
			mergeRates(pm, nm, effective)
		}
	}
	for key, pm := range prev {
		if _, ok := next[key]; !ok {
			next[key] = pm
		}
	}
}

func mergeRates(prev, next *pricing.Model, effective pricing.Date) bool {
	latest, fresh := prev.Rates[len(prev.Rates)-1], next.Rates[0]
	// A newly free route needs review before replacing a paid rate.
	if (latest.In > 0 || latest.Out > 0) && fresh.In == 0 && fresh.Out == 0 {
		fmt.Fprintf(os.Stderr, "Retaining paid rates for %s: upstream now reports zero; review required\n", next.ID)
		next.Rates = prev.Rates
		return false
	}
	if sameRate(latest, fresh) {
		next.Rates = prev.Rates
		return false
	}
	if latest.CacheRead == 0 && fresh.CacheRead > 0 {
		filled := latest
		filled.CacheRead = fresh.CacheRead
		filled.Source = fresh.Source
		if sameRate(filled, fresh) {
			next.Rates = append([]pricing.Rate{}, prev.Rates...)
			next.Rates[len(next.Rates)-1] = filled
			return true
		}
	}
	// a faster tier's card turning up on an unchanged standard card is the
	// same kind of correction: those prices applied all along
	if (latest.Priority == nil && fresh.Priority != nil) || (latest.Ultrafast == nil && fresh.Ultrafast != nil) {
		filled := latest
		filled.Priority = cmpOr(latest.Priority, fresh.Priority)
		filled.Ultrafast = cmpOr(latest.Ultrafast, fresh.Ultrafast)
		if sameRate(filled, fresh) {
			next.Rates = append([]pricing.Rate{}, prev.Rates...)
			next.Rates[len(next.Rates)-1] = filled
			return true
		}
	}
	fresh.From = effective
	next.Rates = append(append([]pricing.Rate{}, prev.Rates...), fresh)
	return true
}

func cmpOr(a, b *pricing.SpeedRate) *pricing.SpeedRate {
	if a != nil {
		return a
	}
	return b
}

func sameRate(a, b pricing.Rate) bool {
	return a.In == b.In && a.Out == b.Out &&
		a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite &&
		a.CacheWrite1h == b.CacheWrite1h &&
		a.TierThreshold == b.TierThreshold && a.TierIn == b.TierIn && a.TierOut == b.TierOut &&
		a.TierCacheRead == b.TierCacheRead && a.TierCacheWrite == b.TierCacheWrite &&
		sameSpeed(a.Priority, b.Priority) && sameSpeed(a.Ultrafast, b.Ultrafast)
}
