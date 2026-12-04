// ADR-0001
package pricing

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Confidence uint8

const (
	// ConfidenceUnpriced means no rate is known. Cost is zero and must be
	// reported as unknown, never as $0.00 of real spend.
	ConfidenceUnpriced Confidence = iota
	ConfidenceAlias
	ConfidenceProvider
	ConfidenceExact
)

func (c Confidence) String() string {
	switch c {
	case ConfidenceExact:
		return "exact"
	case ConfidenceProvider:
		return "provider"
	case ConfidenceAlias:
		return "alias"
	default:
		return "unpriced"
	}
}

type Rate struct {
	From         Date    `json:"from"`
	In           float64 `json:"in"`
	Out          float64 `json:"out"`
	CacheRead    float64 `json:"cache_read"`
	CacheWrite   float64 `json:"cache_write"`
	CacheWrite1h float64 `json:"cache_write_1h,omitempty"`

	TierThreshold  int64   `json:"tier_threshold,omitempty"`
	TierIn         float64 `json:"tier_in,omitempty"`
	TierOut        float64 `json:"tier_out,omitempty"`
	TierCacheRead  float64 `json:"tier_cache_read,omitempty"`
	TierCacheWrite float64 `json:"tier_cache_write,omitempty"`

	// Source is the provider this rate was taken from, kept so a surprising
	// number can be traced back to whoever published it.
	Source string `json:"source,omitempty"`

	Schedule string       `json:"schedule,omitempty"`
	OffPeak  *OffPeakRate `json:"off_peak,omitempty"`

	Priority  *SpeedRate `json:"priority,omitempty"`
	Ultrafast *SpeedRate `json:"ultrafast,omitempty"`
}

// SpeedRate is a faster tier's card. It shares the standard card's long-context
// threshold. A blank tier field means the vendor scales that field like input.
type SpeedRate struct {
	In             float64 `json:"in"`
	Out            float64 `json:"out"`
	CacheRead      float64 `json:"cache_read,omitempty"`
	CacheWrite     float64 `json:"cache_write,omitempty"`
	TierIn         float64 `json:"tier_in,omitempty"`
	TierOut        float64 `json:"tier_out,omitempty"`
	TierCacheRead  float64 `json:"tier_cache_read,omitempty"`
	TierCacheWrite float64 `json:"tier_cache_write,omitempty"`
}

func (r Rate) ForService(tier string) Rate {
	var s *SpeedRate
	switch tier {
	case "priority":
		s = r.Priority
	case "ultrafast":
		s = r.Ultrafast
	}
	if s == nil || s.In <= 0 || s.Out <= 0 || r.In <= 0 || r.Out <= 0 {
		return r
	}
	scale := s.In / r.In
	pick := func(v, standard float64) float64 {
		if v > 0 {
			return v
		}
		return standard * scale
	}
	fast := r
	fast.In, fast.Out = s.In, s.Out
	fast.CacheRead = pick(s.CacheRead, r.CacheRead)
	fast.CacheWrite = pick(s.CacheWrite, r.CacheWrite)
	fast.CacheWrite1h = r.CacheWrite1h * scale
	if r.TierThreshold > 0 {
		fast.TierIn = pick(s.TierIn, r.TierIn)
		fast.TierOut = s.TierOut
		if fast.TierOut <= 0 {
			fast.TierOut = r.TierOut * s.Out / r.Out
		}
		fast.TierCacheRead = pick(s.TierCacheRead, r.TierCacheRead)
		fast.TierCacheWrite = pick(s.TierCacheWrite, r.TierCacheWrite)
	}
	fast.Priority, fast.Ultrafast = nil, nil
	return fast
}

type OffPeakRate struct {
	In         float64 `json:"in"`
	Out        float64 `json:"out"`
	CacheRead  float64 `json:"cached_read"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

type Schedule struct {
	Days []int `json:"days"`
	// Windows are [start, end) pairs of "HH:MM" strings, in UTC.
	Windows [][]string `json:"windows"`
}

func (s Schedule) covers(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	u := t.UTC()
	// Python's weekday() is Monday=0; Go's is Sunday=0.
	weekday := (int(u.Weekday()) + 6) % 7
	found := false
	for _, d := range s.Days {
		if d == weekday {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	minutes := u.Hour()*60 + u.Minute()
	for _, w := range s.Windows {
		if len(w) < 2 {
			continue
		}
		start, err1 := parseHHMM(w[0])
		end, err2 := parseHHMM(w[1])
		if err1 != nil || err2 != nil {
			continue
		}
		if start <= minutes && minutes < end {
			return true
		}
	}
	return false
}

func parseHHMM(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil {
		return 0, err
	}
	return h*60 + m, nil
}

func (r Rate) atTime(t time.Time, schedules map[string]Schedule) Rate {
	if r.Schedule == "" || r.OffPeak == nil {
		return r
	}
	sched, ok := schedules[r.Schedule]
	if !ok || sched.covers(t) {
		return r
	}
	off := *r.OffPeak
	r.In = off.In
	r.Out = off.Out
	r.CacheRead = off.CacheRead
	if off.CacheWrite != 0 {
		r.CacheWrite = off.CacheWrite
	}
	r.TierThreshold = 0
	r.TierIn, r.TierOut, r.TierCacheRead, r.TierCacheWrite = 0, 0, 0, 0
	return r
}

func (r Rate) ForContext(ctx int64) (in, out, cacheRead, cacheWrite float64) {
	if r.TierThreshold > 0 && ctx > r.TierThreshold {
		in, out, cacheRead, cacheWrite = r.TierIn, r.TierOut, r.TierCacheRead, r.TierCacheWrite
		// a blank tier cache field falls back to the base card, scaled for Claude by the tier input multiplier
		if cacheRead == 0 && r.CacheRead > 0 {
			cacheRead = r.CacheRead
			if r.CacheWrite1h > 0 && r.In > 0 && r.TierIn > 0 {
				cacheRead = r.CacheRead * r.TierIn / r.In
			}
		}
		if cacheWrite == 0 {
			cacheWrite = r.CacheWrite
		}
		return in, out, cacheRead, cacheWrite
	}
	return r.In, r.Out, r.CacheRead, r.CacheWrite
}

type Model struct {
	ID         string `json:"id"`
	Rates      []Rate `json:"rates"`
	FirstParty bool   `json:"first_party,omitempty"`
}

// price calls older than the history with the oldest rate and flag the date mismatch
func (m *Model) rateAt(t time.Time) (Rate, bool) {
	if len(m.Rates) == 0 {
		return Rate{}, false
	}
	if t.IsZero() {
		return m.Rates[len(m.Rates)-1], true
	}
	d := DateOf(t)
	i := sort.Search(len(m.Rates), func(i int) bool {
		return m.Rates[i].From.After(d)
	})
	if i == 0 {
		return m.Rates[0], true
	}
	return m.Rates[i-1], true
}

type Table struct {
	Updated    Date
	Models     map[string]*Model
	ByProvider map[string]*Model
	Aliases    map[string]string
	Schedules  map[string]Schedule
}

const providerSep = "\x00"

func providerKey(provider, model string) string {
	return strings.ToLower(strings.TrimSpace(provider)) + providerSep + model
}

func Normalize(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ""
	}
	for _, prefix := range []string{"openrouter/", "fireworks/", "together/", "accounts/fireworks/models/", "models/"} {
		m = strings.TrimPrefix(m, prefix)
	}
	// Vendor-namespaced ids from aggregators: "moonshotai/kimi-k2" -> keep the
	// tail, which is what the first-party table is keyed on.
	if i := strings.LastIndex(m, "/"); i >= 0 && i < len(m)-1 {
		m = m[i+1:]
	}
	// numeric deployment revisions and :latest do not identify model weights
	if i := strings.Index(m, ":"); i > 0 {
		tag := m[i+1:]
		if tag == "latest" || (tag != "" && strings.Trim(tag, "0123456789") == "") {
			m = m[:i]
		}
	}
	m = strings.TrimSuffix(m, "-latest")
	return m
}

func (tbl *Table) Canonical(model, provider string) (string, bool) {
	id := Normalize(model)
	if canon, ok := tbl.Aliases[id]; ok {
		return canon, true
	}
	known := func(candidate string) bool {
		_, listed := tbl.Models[candidate]
		_, providerListed := tbl.ByProvider[providerKey(provider, candidate)]
		return listed || providerListed
	}
	if known(id) {
		return id, false
	}
	candidate := id
	if i := strings.IndexByte(id, ':'); i > 0 && localSizeTag().MatchString(id[i+1:]) {
		candidate = id[:i] + "-" + id[i+1:]
		if known(candidate) {
			return candidate, true
		}
	}
	if loc := quantSuffix().FindStringIndex(candidate); loc != nil {
		if base := candidate[:loc[0]]; known(base) {
			return base, true
		}
	}
	return id, false
}

// compiled on first use, so commands that never price anything skip the work
// at startup
var (
	localSizeTag = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[bm](-|$)`)
	})
	quantSuffix = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`-(q[2-8](_[01]|_k(_[sml])?)?|iq[1-4]_(xxs|xs|s|m|nl)|f16|fp16|bf16)$`)
	})
)

func (tbl *Table) Lookup(model, provider string, t time.Time) (Rate, Confidence, bool) {
	lookupID, aliased := tbl.Canonical(model, provider)
	if lookupID == "" {
		return Rate{}, ConfidenceUnpriced, false
	}
	confidence := ConfidenceExact
	if aliased {
		confidence = ConfidenceAlias
	}
	// A recorded provider is authoritative: it tells us who actually billed the
	// call, markup included.
	if provider != "" {
		if m, ok := tbl.ByProvider[providerKey(provider, lookupID)]; ok {
			if r, ok := m.rateAt(t); ok {
				return r.atTime(t, tbl.Schedules), ConfidenceProvider, true
			}
		}
	}
	if m, ok := tbl.Models[lookupID]; ok {
		if r, ok := m.rateAt(t); ok {
			return r.atTime(t, tbl.Schedules), confidence, true
		}
	}
	return Rate{}, ConfidenceUnpriced, false
}

func (tbl *Table) Find(query string) (*Model, string, bool) {
	id := Normalize(query)
	if id == "" {
		return nil, "", false
	}
	canonical, _ := tbl.Canonical(query, "")
	if m, ok := tbl.Models[canonical]; ok {
		return m, id, true
	}
	return nil, id, false
}
