package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

//go:embed firstparty.json
var firstPartyJSON []byte

type firstPartyFile struct {
	Models map[string]*pricing.Model `json:"models"`
	Dates  map[string][]pricing.Date `json:"dates"`
}

func applyFirstParty(ds *dataset, upstreamFirstParty map[string]bool) map[string]bool {
	applied := map[string]bool{}
	var f firstPartyFile
	if err := json.Unmarshal(firstPartyJSON, &f); err != nil {
		fatal("firstparty.json: %v", err)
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
	return applied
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
