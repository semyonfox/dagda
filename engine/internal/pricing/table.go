// ADR-0001
package pricing

import (
	"slices"
	"strconv"
	"strings"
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

	late        bool  // starts after the call it was picked for
	from, until int64 // bounds of a resolved price within the report day
	higher      *Rate // the card for prompts past this one's threshold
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
	fast.Priority, fast.Ultrafast, fast.higher = nil, nil, nil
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

// windows use UTC and weekdays start on Monday
func (s Schedule) window(t time.Time) (bool, int64, int64) {
	if t.IsZero() {
		return false, 0, 0
	}
	u := t.UTC()
	h, m, sec := u.Clock()
	now := h*60 + m
	midnight := u.Unix() - int64(now*60+sec)
	from, until := 0, 24*60
	peak := false
	if slices.Contains(s.Days, (int(u.Weekday())+6)%7) {
		for _, w := range s.Windows {
			if len(w) < 2 {
				continue
			}
			start, end := minutes(w[0]), minutes(w[1])
			switch {
			case start < 0 || end <= start:
				continue
			case start > now:
				until = min(until, start)
			case end <= now:
				from = max(from, end)
			default:
				from, until, peak = start, end, true
			}
		}
	}
	return peak, midnight + int64(from)*60, midnight + int64(until)*60
}

func minutes(s string) int {
	hour, minute, ok := strings.Cut(strings.TrimSpace(s), ":")
	h, errH := strconv.Atoi(hour)
	m, errM := strconv.Atoi(minute)
	if !ok || errH != nil || errM != nil || h < 0 || h > 24 || m < 0 || m >= 60 || h == 24 && m != 0 {
		return -1
	}
	return h*60 + m
}

// PredatesHistory reports a call from before the oldest known price
func (r *Rate) PredatesHistory() bool { return r.late }

func (r *Rate) Validity(t time.Time) (int64, int64) {
	_, from, until := LocalDay(t)
	if r.from != 0 {
		from = max(from, r.from)
	}
	if r.until != 0 {
		until = min(until, r.until)
	}
	return from, until
}

func (r Rate) atTime(t time.Time, schedules map[string]Schedule) Rate {
	if r.Schedule == "" || r.OffPeak == nil {
		return r
	}
	sched, ok := schedules[r.Schedule]
	if !ok {
		return r
	}
	peak, from, until := sched.window(t)
	r.from = max(r.from, from)
	if r.until == 0 || until < r.until {
		r.until = until
	}
	if peak {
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

func (r *Rate) ForContext(ctx int64) (in, out, cacheRead, cacheWrite float64) {
	for r.higher != nil && ctx > r.higher.TierThreshold {
		r = r.higher
	}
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
	n := len(m.Rates)
	if n == 0 {
		return Rate{}, false
	}
	if t.IsZero() {
		return m.rateAt(time.Now())
	}
	d := DateOf(t)
	for i := n - 1; i >= 0; i-- {
		r := &m.Rates[i]
		if r.from != 0 && t.Unix() >= r.from || r.from == 0 && !r.From.After(d) {
			return *r, true
		}
	}
	first := m.Rates[0]
	first.late = true
	return first, true
}

// Table answers price lookups. The maps come first and hold the user's own
// prices when there's a dataset behind them.
type Table struct {
	Updated    Date
	Models     map[string]*Model
	ByProvider map[string]*Model
	Aliases    map[string]string
	Schedules  map[string]Schedule

	data *dataset
}

func (d *dataset) table() *Table {
	return &Table{
		Updated:    d.updated,
		Models:     map[string]*Model{},
		ByProvider: map[string]*Model{},
		Aliases:    map[string]string{},
		Schedules:  d.schedules,
		data:       d,
	}
}

func (tbl *Table) model(id string) (*Model, bool) {
	if m, ok := tbl.Models[id]; ok {
		return m, true
	}
	return tbl.data.model(id)
}

func (tbl *Table) alias(id string) (string, bool) {
	if to, ok := tbl.Aliases[id]; ok {
		return to, true
	}
	// an alias is followed first, so a bundled one would hide the user's price
	if _, own := tbl.Models[id]; own || tbl.data == nil {
		return "", false
	}
	return tbl.data.alias(id)
}

// HigherTierKey names the provider card that continues a card past its long
// context threshold. A card has room for one threshold, so where a vendor has
// more, the next card starts from the last one's long context prices
func HigherTierKey(source string, threshold int64) string {
	return source + "@" + strconv.FormatInt(threshold, 10)
}

// HigherTier is the card for prompts past r's long context threshold, if any
func (tbl *Table) HigherTier(r *Rate, id string, t time.Time) *Rate {
	if r.TierThreshold <= 0 || r.Source == "" {
		return nil
	}
	m, ok := tbl.byProvider(HigherTierKey(r.Source, r.TierThreshold), id)
	if !ok {
		return nil
	}
	next, ok := m.rateAt(t)
	// a card left over from other prices doesn't continue this one
	if !ok || next.TierThreshold <= r.TierThreshold || next.In != r.TierIn || next.Out != r.TierOut {
		return nil
	}
	next.higher = tbl.HigherTier(&next, id, t)
	return &next
}

const providerSep = "\x00"

func providerKey(provider, model string) string {
	return normASCII(provider) + providerSep + model
}

func normASCII(s string) string {
	if s == "" {
		return ""
	}
	if s[0] > ' ' && s[len(s)-1] > ' ' {
		clean := true
		for i := 0; i < len(s); i++ {
			c := s[i]
			if (c >= 'A' && c <= 'Z') || c >= 0x80 {
				clean = false
				break
			}
		}
		if clean {
			return s
		}
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func (tbl *Table) byProvider(normProvider, model string) (*Model, bool) {
	if normProvider == "" {
		return nil, false
	}
	key := normProvider + providerSep + model
	if m, ok := tbl.ByProvider[key]; ok {
		return m, true
	}
	// the user's price for a model stands whichever provider ran it
	if _, own := tbl.Models[model]; own || tbl.data == nil {
		return nil, false
	}
	key = normProvider + writtenSep + model
	return tbl.data.decode(key, tbl.data.byProvider[key], tbl.data.sorted.byProvider)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var normalizePrefixes = [...]string{
	"openrouter/",
	"fireworks/",
	"together/",
	"accounts/fireworks/models/",
	"models/",
}

func Normalize(model string) string {
	m := normASCII(model)
	// each cut can expose another ("gpt-5:0-latest", "models/openrouter/"), so repeat until nothing changes
	for {
		next := normalizeOnce(m)
		if next == m {
			return m
		}
		m = next
	}
}

func normalizeOnce(m string) string {
	if m == "" {
		return ""
	}
	if strings.IndexByte(m, '/') >= 0 {
		for _, prefix := range normalizePrefixes {
			m = strings.TrimPrefix(m, prefix)
		}
		// Vendor-namespaced ids from aggregators: "moonshotai/kimi-k2" -> keep the
		// tail, which is what the first-party table is keyed on.
		if i := strings.LastIndexByte(m, '/'); i >= 0 && i < len(m)-1 {
			m = m[i+1:]
		}
	}
	// numeric deployment revisions and :latest do not identify model weights
	if i := strings.IndexByte(m, ':'); i > 0 {
		tag := m[i+1:]
		if tag == "latest" || isAllDigits(tag) {
			m = m[:i]
		}
	}
	for strings.HasSuffix(m, "-latest") {
		m = strings.TrimSuffix(m, "-latest")
	}
	// Claude Code writes a context window after some names, as in "[1m]"
	if m = strings.TrimSpace(m); m != "" && m[len(m)-1] == ']' {
		if i := strings.LastIndexByte(m, '['); i > 0 && hasLocalSizeTag(m[i+1:len(m)-1]) {
			m = strings.TrimSpace(m[:i])
		}
	}
	return m
}

func hasLocalSizeTag(s string) bool {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			return false
		}
	}
	if i >= len(s) || (s[i] != 'b' && s[i] != 'm') {
		return false
	}
	i++
	return i == len(s) || s[i] == '-'
}

func stripQuantSuffix(s string) (string, bool) {
	i := strings.LastIndexByte(s, '-')
	if i < 0 {
		return "", false
	}
	suf := s[i+1:]
	switch suf {
	case "f16", "fp16", "bf16":
		return s[:i], true
	}
	if len(suf) >= 2 && suf[0] == 'q' && suf[1] >= '2' && suf[1] <= '8' {
		switch suf[2:] {
		case "", "_0", "_1", "_k", "_k_s", "_k_m", "_k_l":
			return s[:i], true
		}
		return "", false
	}
	if len(suf) >= 4 && suf[0] == 'i' && suf[1] == 'q' && suf[2] >= '1' && suf[2] <= '4' && suf[3] == '_' {
		switch suf[4:] {
		case "xxs", "xs", "s", "m", "nl":
			return s[:i], true
		}
	}
	return "", false
}

func (tbl *Table) Canonical(model, provider string) (string, bool) {
	id := Normalize(model)
	if canon, ok := tbl.alias(id); ok {
		return canon, true
	}
	np := normASCII(provider)
	known := func(candidate string) bool {
		if _, listed := tbl.model(candidate); listed {
			return true
		}
		_, providerListed := tbl.byProvider(np, candidate)
		return providerListed
	}
	if known(id) {
		return id, false
	}
	candidate := id
	if i := strings.IndexByte(id, ':'); i > 0 && hasLocalSizeTag(id[i+1:]) {
		candidate = id[:i] + "-" + id[i+1:]
		if known(candidate) {
			return candidate, true
		}
	}
	if base, ok := stripQuantSuffix(candidate); ok && known(base) {
		return base, true
	}
	return id, false
}

// PublicName is a model's name in the published prices, without the region or
// tier some hosts add after it. A name only the user's own price file has isn't
// public
func (tbl *Table) PublicName(model string) (string, bool) {
	id := Normalize(model)
	if i := strings.IndexAny(id, "@:"); i > 0 {
		if _, ok := tbl.data.model(id[:i]); ok {
			return id[:i], true
		}
	}
	_, ok := tbl.data.model(id)
	return id, ok
}

func (tbl *Table) Resolve(model, provider string, t time.Time) (Rate, Confidence, string, bool) {
	id := Normalize(model)
	if id == "" {
		return Rate{}, ConfidenceUnpriced, "", false
	}
	np := normASCII(provider)

	pick := func(lookupID string, aliased bool) (Rate, Confidence, string, bool, bool) {
		confidence := ConfidenceExact
		if aliased {
			confidence = ConfidenceAlias
		}
		found := false
		at := func(m *Model) (Rate, bool) {
			found = true
			r, ok := m.rateAt(t)
			if ok {
				r = r.atTime(t, tbl.Schedules)
				r.higher = tbl.HigherTier(&r, lookupID, t)
			}
			return r, ok
		}
		if m, ok := tbl.byProvider(np, lookupID); ok {
			if r, ok := at(m); ok {
				return r, ConfidenceProvider, lookupID, true, true
			}
		}
		if m, ok := tbl.model(lookupID); ok {
			if r, ok := at(m); ok {
				return r, confidence, lookupID, true, true
			}
		}
		return Rate{}, ConfidenceUnpriced, id, false, found
	}

	if canon, ok := tbl.alias(id); ok {
		if canon == "" {
			return Rate{}, ConfidenceUnpriced, id, false
		}
		r, conf, outID, priced, _ := pick(canon, true)
		return r, conf, outID, priced
	}
	if r, conf, canon, priced, found := pick(id, false); found {
		return r, conf, canon, priced
	}
	candidate := id
	if i := strings.IndexByte(id, ':'); i > 0 && hasLocalSizeTag(id[i+1:]) {
		candidate = id[:i] + "-" + id[i+1:]
		if r, conf, canon, priced, found := pick(candidate, true); found {
			return r, conf, canon, priced
		}
	}
	if base, ok := stripQuantSuffix(candidate); ok {
		if r, conf, canon, priced, found := pick(base, true); found {
			return r, conf, canon, priced
		}
	}
	return Rate{}, ConfidenceUnpriced, id, false
}

func (tbl *Table) Lookup(model, provider string, t time.Time) (Rate, Confidence, bool) {
	r, conf, _, ok := tbl.Resolve(model, provider, t)
	return r, conf, ok
}

func (tbl *Table) Find(query string) (*Model, string, bool) {
	id := Normalize(query)
	if id == "" {
		return nil, "", false
	}
	canonical, _ := tbl.Canonical(query, "")
	if m, ok := tbl.model(canonical); ok {
		return m, id, true
	}
	return nil, id, false
}
