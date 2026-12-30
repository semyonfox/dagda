package main

import (
	"regexp"
	"sort"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

const modelsDevURL = "https://models.dev/api.json"

// a first-party rate wins even when a reseller lists the same model for less
var firstParty = []string{
	"openai",
	"anthropic",
	"google",
	"google-vertex",
	"google-vertex-anthropic",
	"deepseek",
	"xai",
	"moonshotai",
	"minimax",
	// z.ai is the international dollar card, zhipuai the yuan one for China
	"zai",
	"zhipuai",
	"alibaba",
	"mistral",
	"meta",
	"cohere",
	"nvidia",
	"xiaomi",
	"stepfun-ai",
	"stepfun",
	"inception",
	"morph",
	"perplexity",
	"llama",
}

// infraFallback ranks providers that host open-weight models nobody publishes
// first-party. Used only after every firstParty option has missed.
var infraFallback = []string{
	"groq", "cerebras", "fireworks-ai", "together-ai", "deepinfra",
	"sambanova", "vercel", "azure", "amazon-bedrock",
}

// several vendors also sell access to other labs' models
var familyOwners = map[string]string{
	"grok": "xai", "gpt": "openai", "claude": "anthropic", "gemini": "google",
	"deepseek": "deepseek", "kimi": "moonshotai", "minimax": "minimax", "glm": "zai",
	"step": "stepfun-ai", "codestral": "mistral", "mistral": "mistral", "llama": "meta",
	"qwen": "alibaba", "qwen3": "alibaba", "qwen4": "alibaba",
}

func rankFor(id, provider string) (tier int, rank int) {
	for i, p := range firstParty {
		if p != provider {
			continue
		}
		family, _, _ := strings.Cut(id, "-")
		owner := familyOwners[family]
		if owner == "" || owner == provider || (owner == "zai" && provider == "zhipuai") {
			return 0, i
		}
		return 1, i
	}
	for i, p := range infraFallback {
		if p == provider {
			return 2, i
		}
	}
	return 3, 0
}

// schema 2 uses an exclusive lower bound. xAI's higher price starts at 200k
func contextLimit(provider, id string, size int64) int64 {
	if provider == "xai" && strings.HasPrefix(id, "grok-4.") && size == 200_000 {
		return 199_999
	}
	return size
}

func better(aTier, aRank, bTier, bRank int) bool {
	if aTier != bTier {
		return aTier < bTier
	}
	return aRank < bRank
}

// providerAliases map models.dev provider ids onto the names our scanners
// record in a turn's Provider field, so provider-keyed lookups actually hit.
var providerAliases = map[string]string{
	"fireworks-ai":            "fireworks",
	"together-ai":             "together",
	"moonshotai":              "moonshot",
	"google-vertex-anthropic": "vertex-anthropic",
}

type mdCost struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Tiers      []mdTier `json:"tiers"`
}

type mdTier struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Tier       struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
}

type mdModel struct {
	ID   string  `json:"id"`
	Cost *mdCost `json:"cost"`
}

type mdProvider struct {
	ID     string             `json:"id"`
	Models map[string]mdModel `json:"models"`
}

type candidate struct {
	tier, rank int
	rate       pricing.Rate
	// prefer an explicit price over the full-input fallback
	hasCacheRead bool
}

func (c candidate) beats(cur candidate) bool {
	if c.tier != cur.tier || c.rank != cur.rank {
		return better(c.tier, c.rank, cur.tier, cur.rank)
	}
	samePrice := c.rate.In == cur.rate.In && c.rate.Out == cur.rate.Out
	return samePrice && c.hasCacheRead && !cur.hasCacheRead
}

func build(providers map[string]mdProvider, effective pricing.Date) *dataset {
	ds := &dataset{
		Schema:     pricing.SchemaVersion,
		Updated:    effective,
		Sources:    []string{modelsDevURL},
		Models:     map[string]*pricing.Model{},
		ByProvider: map[string]*pricing.Model{},
		Aliases:    map[string]string{},
	}
	best := map[string]candidate{}

	// Sorted iteration keeps output deterministic; correctness comes from the
	// ranking, never from iteration order.
	provIDs := make([]string, 0, len(providers))
	for id := range providers {
		provIDs = append(provIDs, id)
	}
	sort.Strings(provIDs)

	for _, provID := range provIDs {
		prov := providers[provID]
		modelIDs := make([]string, 0, len(prov.Models))
		for id := range prov.Models {
			modelIDs = append(modelIDs, id)
		}
		sort.Strings(modelIDs)

		for _, modelID := range modelIDs {
			m := prov.Models[modelID]
			if m.Cost == nil {
				continue
			}
			id := pricing.Normalize(modelID)
			if id == "" {
				continue
			}
			rate, ok := toRate(*m.Cost, id, provID, effective)
			if !ok || planPlaceholder(rate) {
				continue
			}

			// Provider-keyed entry: always recorded, so a scanner that knows
			// the route gets the real (marked-up or discounted) price.
			key := providerLookupKey(provID, id)
			ds.ByProvider[key] = &pricing.Model{ID: id, Rates: []pricing.Rate{rate}}
			below := rate.TierThreshold
			for _, higher := range higherTiers(rate, *m.Cost, id, provID) {
				ds.ByProvider[pricing.HigherTierKey(provID, below)+"\x00"+id] = &pricing.Model{ID: id, Rates: []pricing.Rate{higher}}
				below = higher.TierThreshold
			}

			tier, rank := rankFor(id, provID)
			cand := candidate{tier: tier, rank: rank, rate: rate, hasCacheRead: m.Cost.CacheRead != nil}
			if cur, seen := best[id]; !seen || cand.beats(cur) {
				best[id] = cand
			}
		}
	}

	for id, c := range best {
		ds.Models[id] = &pricing.Model{
			ID:         id,
			Rates:      []pricing.Rate{c.rate},
			FirstParty: c.tier == 0,
		}
	}
	buildAliases(ds)
	return ds
}

// planPlaceholder spots a subscription plan's zero, which means the plan covers
// the call, not that the vendor lists the model for free. ADR-0001 keeps plan
// payments apart from list value, so the vendor's own card applies instead.
func planPlaceholder(r pricing.Rate) bool {
	plan := r.Source == "kimi-for-coding" || strings.Contains(r.Source, "-plan")
	return plan && r.In == 0 && r.Out == 0
}

func toRate(c mdCost, modelID, provID string, effective pricing.Date) (pricing.Rate, bool) {
	in, okIn := sane(c.Input)
	out, okOut := sane(c.Output)
	if !okIn || !okOut {
		return pricing.Rate{}, false
	}
	r := pricing.Rate{From: effective, In: in, Out: out, Source: provID}
	if v, ok := sane(c.CacheRead); ok {
		r.CacheRead = v
	} else {
		r.CacheRead = readPrice(provID, modelID, in)
	}

	anthropicFamily := provID == "anthropic" || strings.HasPrefix(modelID, "claude")
	if v, ok := sane(c.CacheWrite); ok {
		r.CacheWrite = v
	} else if provID == "minimax" && modelID == "minimax-m2" && in == 0.30 {
		r.CacheWrite = 0.375
	} else if anthropicFamily {
		// Anthropic bills a 5-minute cache write at 1.25x input. nobody else
		// gets that guess, they fall back to the input rate
		r.CacheWrite = in * 1.25
	} else {
		r.CacheWrite = in
	}
	if anthropicFamily {
		r.CacheWrite1h = in * 2.0
	}

	for _, t := range c.Tiers {
		if addTier(&r, t, c, modelID, provID) {
			break
		}
	}
	return r, true
}

func addTier(r *pricing.Rate, t mdTier, c mdCost, modelID, provID string) bool {
	if t.Tier.Type != "context" || t.Tier.Size <= 0 {
		return false
	}
	ti, okTi := sane(t.Input)
	to, okTo := sane(t.Output)
	if !okTi && !okTo {
		return false
	}
	anthropicFamily := provID == "anthropic" || strings.HasPrefix(modelID, "claude")
	r.TierThreshold = contextLimit(provID, modelID, t.Tier.Size)
	r.TierIn, r.TierOut = ti, to
	if v, ok := sane(t.CacheRead); ok {
		r.TierCacheRead = v
	} else if c.CacheRead == nil && ti > 0 {
		r.TierCacheRead = readPrice(provID, modelID, ti)
	} else if anthropicFamily && r.In > 0 && r.CacheRead > 0 && ti > 0 {
		r.TierCacheRead = r.CacheRead * ti / r.In
	}
	if v, ok := sane(t.CacheWrite); ok {
		r.TierCacheWrite = v
	} else if anthropicFamily {
		r.TierCacheWrite = ti * 1.25
	} else {
		r.TierCacheWrite = ti
	}
	return true
}

// a card holds one long-context threshold. Alibaba's have up to three, so each
// further one gets its own card, which starts from the prices before it
func higherTiers(r pricing.Rate, c mdCost, modelID, provID string) []pricing.Rate {
	var out []pricing.Rate
	for _, t := range c.Tiers {
		if t.Tier.Size <= r.TierThreshold {
			continue
		}
		next := pricing.Rate{From: r.From, In: r.TierIn, Out: r.TierOut, CacheRead: r.TierCacheRead, CacheWrite: r.TierCacheWrite, CacheWrite1h: r.CacheWrite1h, Source: provID}
		if next.CacheRead == 0 {
			next.CacheRead = r.CacheRead
		}
		if addTier(&next, t, c, modelID, provID) {
			out = append(out, next)
			r = next
		}
	}
	return out
}

// the old format cannot distinguish omitted and free reads. only
// backfill the specific vendor cards we could verify
func repairMissingRead(id string, r *pricing.Rate) {
	if r.CacheRead != 0 || r.From.After(pricing.Date{Y: 2026, M: 12, D: 29}) {
		return
	}
	switch {
	case r.Source == "openai" && (id == "gpt-5-pro" || id == "o1-pro" || id == "o3-pro"):
		r.CacheRead = r.In
	case r.Source == "minimax" && id == "minimax-m2" && r.In == 0.30:
		r.CacheRead, r.CacheWrite = 0.03, 0.375
	case r.Source == "alibaba" && id == "qwen3.5-plus":
		r.CacheRead, r.TierCacheRead = r.In/10, r.TierIn/10
	}
}

// no published discount means the normal input rate. explicit zeroes
// never reach this fallback. see ADR-0001 for the two omitted discounts
func readPrice(provider, id string, input float64) float64 {
	switch {
	case provider == "minimax" && id == "minimax-m2" && input == 0.30:
		return 0.03
	case provider == "alibaba" && id == "qwen3.5-plus":
		return input / 10
	}
	return input
}

func sane(v *float64) (float64, bool) {
	if v == nil {
		return 0, false
	}
	f := *v
	if f < minRate || f > maxRate {
		return 0, false
	}
	return f, true
}

func providerLookupKey(provID, modelID string) string {
	name := provID
	if alias, ok := providerAliases[provID]; ok {
		name = alias
	}
	return strings.ToLower(name) + "\x00" + modelID
}

func buildAliases(ds *dataset) {
	add := func(from, to string) {
		if from == "" || from == to {
			return
		}
		if _, taken := ds.Models[from]; taken {
			return
		}
		if _, dup := ds.Aliases[from]; dup {
			return
		}
		ds.Aliases[from] = to
	}
	ids := make([]string, 0, len(ds.Models))
	for id := range ds.Models {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		// agents and vendors use different separators for some versions, including kimi-k2p6
		if strings.Contains(id, ".") {
			add(strings.ReplaceAll(id, ".", "-"), id)
			add(strings.ReplaceAll(id, ".", "p"), id)
		}
		add(id+"-latest", id)
	}
	for _, id := range ids {
		m := datedClaude.FindStringSubmatch(id)
		if m == nil || ds.Models[id].FirstParty {
			continue
		}
		if _, ok := ds.Models[m[1]]; ok {
			ds.Aliases[id] = m[1]
		}
	}
	// Hand-curated equivalences that no rule derives.
	for from, to := range map[string]string{
		"claude-3.5-sonnet": "claude-3-5-sonnet",
		"claude-3.5-haiku":  "claude-3-5-haiku",
		"grok-code-fast":    "grok-code-fast-1",
		// Kimi's coding plan drops the family name
		"k3":                 "kimi-k3",
		"k3-256k":            "kimi-k3",
		"k3.1-pro":           "kimi-k3.1-pro",
		"k3.1-pro-highspeed": "kimi-k3.1-pro-highspeed",
		"k3.2-flash":         "kimi-k3.2-flash",
		// Ollama's size tags share the registry digests of its Instruct tags
		"qwen2.5-coder:3b": "qwen2.5-coder-3b-instruct",
		"qwen2.5-coder:7b": "qwen2-5-coder-7b-instruct",
	} {
		if _, ok := ds.Models[to]; ok {
			add(from, to)
		}
	}
}

var datedClaude = regexp.MustCompile(`^(claude-[a-z0-9.-]+)-20[0-9]{6}$`)
