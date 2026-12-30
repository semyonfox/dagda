package main

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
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
	repairPrevious(prev)
	for _, m := range prev.Models {
		keepVendorRates(m)
	}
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
		// if a cloud price won by mistake, recover the vendor's own history
		if tier, _ := rankFor(id, latest.Source); nm.FirstParty && tier == 1 {
			if own := prev.ByProvider[providerLookupKey(fresh.Source, id)]; own != nil && len(own.Rates) > 0 {
				pm = own
			}
		}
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
	for _, m := range next.Models {
		keepVendorRates(m)
	}
	for _, models := range []map[string]*pricing.Model{next.Models, next.ByProvider} {
		for _, m := range models {
			collapseSameDay(m)
			dropBlips(m)
		}
	}
	return changes
}

// older syncs stored both plan placeholders and missing read prices as zero
func repairPrevious(ds *dataset) {
	for _, models := range []map[string]*pricing.Model{ds.Models, ds.ByProvider} {
		for id, m := range models {
			m.Rates = slices.DeleteFunc(m.Rates, planPlaceholder)
			for i := range m.Rates {
				repairMissingRead(m.ID, &m.Rates[i])
			}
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
		tier, _ := rankFor(m.ID, r.Source)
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
		tier, _ := rankFor(m.ID, blip.Source)
		if tier != 0 && blip.Schedule == "" && sameRate(before, after) && daysBetween(blip.From, after.From) <= blipDays {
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
		if _, ok := next[key]; ok {
			continue
		}
		next[key] = pm
		// earlier calls still need the prices past the old threshold
		if last := pm.Rates[len(pm.Rates)-1]; last.TierThreshold > 0 && droppedTier(key, next) {
			last.From = effective
			last.TierThreshold = 0
			last.TierIn, last.TierOut, last.TierCacheRead, last.TierCacheWrite = 0, 0, 0, 0
			pm.Rates = append(pm.Rates, last)
		}
	}
}

// a card still listed without its further context thresholds has lost them
func droppedTier(key string, next map[string]*pricing.Model) bool {
	provider, id, _ := strings.Cut(key, "\x00")
	provider, _, higher := strings.Cut(provider, "@")
	_, listed := next[providerLookupKey(provider, id)]
	return higher && listed
}

func mergeRates(prev, next *pricing.Model, effective pricing.Date) bool {
	for i := range prev.Rates {
		r := &prev.Rates[i]
		r.TierThreshold = contextLimit(r.Source, prev.ID, r.TierThreshold)
	}
	latest, fresh := prev.Rates[len(prev.Rates)-1], next.Rates[0]
	// a flat snapshot cannot cancel a vendor announcement or price every hour
	if latest.From.After(effective) || latest.Schedule != "" && fresh.Schedule == "" {
		next.Rates = prev.Rates
		warnUnannounced(next, fresh)
		return false
	}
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
		if latest.TierCacheRead == 0 {
			filled.TierCacheRead = fresh.TierCacheRead
		}
		if fresh.CacheRead != fresh.In {
			filled.Source = fresh.Source
		}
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

// announced and scheduled prices are checked by hand, so a new quote can't
// replace them, but someone has to look at it
func warnUnannounced(m *pricing.Model, fresh pricing.Rate) {
	for _, r := range m.Rates {
		if r.In == fresh.In && r.Out == fresh.Out || r.OffPeak != nil && r.OffPeak.In == fresh.In && r.OffPeak.Out == fresh.Out {
			return
		}
	}
	warnf("Keeping the published rates for %s, but %s now says $%v in and $%v out, review required", m.ID, fresh.Source, fresh.In, fresh.Out)
}

func cmpOr(a, b *pricing.SpeedRate) *pricing.SpeedRate {
	if a != nil {
		return a
	}
	return b
}

func sameRate(a, b pricing.Rate) bool {
	if a.Schedule != b.Schedule || (a.OffPeak == nil) != (b.OffPeak == nil) || a.OffPeak != nil && *a.OffPeak != *b.OffPeak {
		return false
	}
	return a.In == b.In && a.Out == b.Out &&
		a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite &&
		a.CacheWrite1h == b.CacheWrite1h &&
		a.TierThreshold == b.TierThreshold && a.TierIn == b.TierIn && a.TierOut == b.TierOut &&
		a.TierCacheRead == b.TierCacheRead && a.TierCacheWrite == b.TierCacheWrite &&
		sameSpeed(a.Priority, b.Priority) && sameSpeed(a.Ultrafast, b.Ultrafast)
}
