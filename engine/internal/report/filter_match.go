package report

import (
	"slices"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

type FilterMatch struct {
	Filter string `json:"filter"`
	Query  string `json:"query"`
	// How is exact, label, contains, typo or none. Only exact and label are
	// spellings the user could have meant literally.
	How     string   `json:"how"`
	Matches []string `json:"matches,omitempty"`
}

func (m FilterMatch) Loose() bool { return m.How != "exact" && m.How != "label" }

func looseHits(query string, keys []string, display, typoName func(string) string) (string, []string) {
	q := strings.ToLower(query)
	var hits []string
	for _, key := range keys {
		if strings.Contains(strings.ToLower(display(key)), q) {
			hits = append(hits, key)
		}
	}
	if len(hits) > 0 {
		return "contains", hits
	}
	// roughly one edit per four characters, so `abc` cannot match half the list
	limit := max(1, len([]rune(q))/4)
	best := limit + 1
	for _, key := range keys {
		d := editDistance(q, strings.ToLower(typoName(key)))
		switch {
		case d < best:
			best, hits = d, []string{key}
		case d == best:
			hits = append(hits, key)
		}
	}
	if best > limit {
		return "none", nil
	}
	return "typo", hits
}

func (c *projectCatalog) resolveProjects(queries []string) []FilterMatch {
	if len(queries) == 0 {
		return nil
	}
	keys := make([]string, 0, len(c.byTurn))
	for _, ref := range c.byTurn {
		keys = append(keys, ref.key)
	}
	keys = uniqueSorted(keys)

	var exact []string
	selected := map[string]bool{}
	matches := make([]FilterMatch, 0, len(queries))
	for _, query := range queries {
		m := FilterMatch{Filter: "project", Query: query}
		if hits := c.exactProjectHits(query); len(hits) > 0 {
			exact = append(exact, query)
			m.How, m.Matches = "exact", c.labelsOf(hits)
			matches = append(matches, m)
			continue
		}
		var hits []string
		for _, key := range keys {
			if strings.EqualFold(c.label(key), query) {
				hits = append(hits, key)
			}
		}
		m.How = "label"
		if len(hits) == 0 {
			m.How, hits = looseHits(query, keys, c.label, func(key string) string { return projectBaseLabel(key, c.home) })
		}
		for _, key := range hits {
			selected[key] = true
		}
		m.Matches = c.labelsOf(hits)
		matches = append(matches, m)
	}
	// the command directory can supply the project key, but exact
	// filters still match the path recorded on the call
	for _, chunk := range c.chunks {
		for i, lookup := range chunk.lookups {
			ref := &chunk.refs[i]
			ref.excluded = !selected[ref.key] && (len(exact) == 0 || !matchProject(exact, lookup.raw, ref.key))
		}
	}
	return matches
}

func resolveModels(queries []string, turns []*model.Record, tbl *pricing.Table) (map[string]bool, []FilterMatch) {
	if len(queries) == 0 {
		return nil, nil
	}
	names := make(map[string][]string)
	pricer := cost.NewPricer(tbl)
	type spelling struct{ raw, shown string }
	seen := map[spelling]bool{}
	for _, t := range turns {
		resolved := pricer.Of(t).Model
		shown := displayModel(t, resolved)
		id := spelling{t.Model, shown}
		if seen[id] {
			continue
		}
		seen[id] = true
		names[shown] = append(names[shown], t.Model, resolved)
	}
	shown := make([]string, 0, len(names))
	for name := range names {
		shown = append(shown, name)
	}
	slices.Sort(shown)

	selected := map[string]bool{}
	matches := make([]FilterMatch, 0, len(queries))
	for _, query := range queries {
		m := FilterMatch{Filter: "model", Query: query}
		var hits []string
		for _, name := range shown {
			if slices.ContainsFunc(names[name], func(s string) bool { return s != "" && strings.EqualFold(s, query) }) {
				hits = append(hits, name)
			}
		}
		if len(hits) > 0 {
			m.How = "exact"
			selected[strings.ToLower(query)] = true
		} else {
			m.How, hits = looseHits(query, shown, func(s string) string { return s }, func(s string) string { return s })
			for _, name := range hits {
				for _, spelling := range names[name] {
					if spelling != "" {
						selected[strings.ToLower(spelling)] = true
					}
				}
			}
		}
		m.Matches = hits
		matches = append(matches, m)
	}
	// keep the original spellings so each call needs no case conversion
	models := map[string]bool{}
	for _, spellings := range names {
		for _, name := range spellings {
			if selected[strings.ToLower(name)] {
				models[name] = true
			}
		}
	}
	return models, matches
}

func (c *projectCatalog) exactProjectHits(query string) []string {
	var hits []string
	for _, ref := range c.byTurn {
		if matchProject([]string{query}, ref.raw, ref.key) {
			hits = append(hits, ref.key)
		}
	}
	return uniqueSorted(hits)
}

func (c *projectCatalog) labelsOf(keys []string) []string {
	labels := make([]string, 0, len(keys))
	for _, key := range keys {
		labels = append(labels, c.label(key))
	}
	slices.Sort(labels)
	return slices.Compact(labels)
}

func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}
