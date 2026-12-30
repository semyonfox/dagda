package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

//go:embed firstparty.json
var firstPartyJSON []byte

//go:embed firstparty_history.json
var firstPartyHistoryJSON []byte

type publishedSeries struct {
	Models    []string       `json:"models"`
	Providers []string       `json:"providers"`
	Rates     []pricing.Rate `json:"rates"`
}

type firstPartyFile struct {
	Checked   pricing.Date                 `json:"checked"`
	History   []publishedSeries            `json:"history"`
	Schedules map[string]pricing.Schedule  `json:"schedules"`
	Holidays  map[string][][2]pricing.Date `json:"holidays"`
	Models    map[string]*pricing.Model    `json:"models"`
	Dates     map[string][]pricing.Date    `json:"dates"`
}

func applyFirstParty(ds *dataset, upstreamFirstParty map[string]bool) map[string]bool {
	applied := map[string]bool{}
	var f firstPartyFile
	if err := errors.Join(json.Unmarshal(firstPartyJSON, &f), json.Unmarshal(firstPartyHistoryJSON, &f)); err != nil {
		fatal("first-party prices: %v", err)
	}
	for id, m := range f.Models {
		if upstreamFirstParty[id] {
			fmt.Fprintf(os.Stderr, "models.dev now publishes %s first-party; remove it from firstparty.json\n", id)
			continue
		}
		m.ID = id
		m.FirstParty = true
		ds.Models[id] = m
		delete(ds.Aliases, id)
		applied[id] = true
	}
	for id, dates := range f.Dates {
		m, ok := ds.Models[id]
		if !ok || len(m.Rates) == 0 {
			fmt.Fprintf(os.Stderr, "firstparty.json dates %s: no such model, skipped\n", id)
			continue
		}
		series := []*pricing.Model{m}
		if vendor, ok := ds.ByProvider[providerLookupKey(m.Rates[0].Source, id)]; ok {
			series = append(series, vendor)
		}
		for _, s := range series {
			if err := redate(s, dates); err != nil {
				fatal("firstparty.json dates %s: %v", id, err)
			}
		}
	}
	if ds.ByProvider == nil {
		ds.ByProvider = make(map[string]*pricing.Model)
	}
	if ds.Schedules == nil {
		ds.Schedules = make(map[string]pricing.Schedule)
	}
	for name, schedule := range f.Schedules {
		ds.Schedules[name] = schedule
	}
	for _, h := range f.History {
		for i, provider := range h.Providers {
			rates := f.ratesFor(h.Rates, provider)
			for _, id := range h.Models {
				key := providerLookupKey(provider, id)
				ds.ByProvider[key] = publishedModel(ds.ByProvider[key], id, rates, f.Checked)
				if i == 0 {
					m := publishedModel(ds.Models[id], id, rates, f.Checked)
					m.FirstParty = true
					ds.Models[id] = m
					delete(ds.Aliases, id)
					applied[id] = len(m.Rates) == len(rates)
				}
			}
		}
	}
	return applied
}

// a confirmed history replaces observations through the last verified date.
// subsequent vendor changes still go through the ordinary merge.
func publishedModel(m *pricing.Model, id string, rates []pricing.Rate, checked pricing.Date) *pricing.Model {
	out := &pricing.Model{ID: id, Rates: slices.Clone(rates)}
	if m == nil {
		return out
	}
	for _, r := range m.Rates {
		last := out.Rates[len(out.Rates)-1]
		if !r.From.After(checked) || !r.From.After(last.From) || r.Source != last.Source || sameRate(last, r) {
			continue
		}
		// the feed can still quote the old price after an announced switch
		if len(out.Rates) == len(rates) && last.From.After(checked) && slices.ContainsFunc(rates, func(old pricing.Rate) bool {
			return sameRate(old, r)
		}) {
			fmt.Fprintf(os.Stderr, "%s still quotes an earlier %s price after %s, keeping the announced rate for review\n", r.Source, id, last.From)
			continue
		}
		out.Rates = append(out.Rates, r)
	}
	return out
}

// encode days off as ordinary dated prices so older readers apply them too
func (f firstPartyFile) ratesFor(rates []pricing.Rate, provider string) []pricing.Rate {
	var out []pricing.Rate
	for i, r := range rates {
		if r.From.IsZero() || i > 0 && !r.From.After(rates[i-1].From) {
			fatal("firstparty_history.json: unordered %s rates at %s", provider, r.From)
		}
		r.Source = provider
		out = append(out, r)
		if r.Schedule == "" {
			continue
		}
		if _, ok := f.Schedules[r.Schedule]; !ok || r.OffPeak == nil {
			fatal("firstparty_history.json: incomplete schedule %s", r.Schedule)
		}
		for _, span := range f.Holidays[r.Schedule] {
			start, resume := span[0], span[1]
			if !start.After(r.From) || i+1 < len(rates) && !start.Before(rates[i+1].From) {
				continue
			}
			if !resume.After(start) || !start.After(out[len(out)-1].From) || i+1 < len(rates) && !resume.Before(rates[i+1].From) {
				fatal("firstparty_history.json: overlapping holiday at %s", start)
			}
			off := r.OffPeak
			next := r
			next.From = resume
			out = append(out, pricing.Rate{From: start, In: off.In, Out: off.Out, CacheRead: off.CacheRead, CacheWrite: off.CacheWrite, Source: provider}, next)
		}
	}
	return out
}

func redate(m *pricing.Model, dates []pricing.Date) error {
	if len(dates) > len(m.Rates) {
		return fmt.Errorf("%d dates for %d rates", len(dates), len(m.Rates))
	}
	for i, d := range dates {
		if i > 0 && !d.After(dates[i-1]) {
			return fmt.Errorf("dates out of order at %s", d)
		}
		if i+1 < len(m.Rates) && i+1 >= len(dates) && !m.Rates[i+1].From.After(d) {
			return fmt.Errorf("%s is not before the next rate, from %s", d, m.Rates[i+1].From)
		}
		m.Rates[i].From = d
	}
	return nil
}
