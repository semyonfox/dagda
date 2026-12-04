// ADR-0001
package cost

import (
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

type Billing uint8

const (
	// BillingAPI is metered pay-per-token against an API key. The list-price
	// figure approximates the real bill.
	BillingAPI Billing = iota
	// subscription cost columns show API list value, while actual payments come from the ledger
	BillingSubscription
	// BillingLocal ran on the user's own hardware. The figure is the cloud
	// equivalent, which doubles as the saving versus renting it.
	BillingLocal
)

func (b Billing) String() string {
	switch b {
	case BillingSubscription:
		return "subscription"
	case BillingLocal:
		return "local"
	default:
		return "api"
	}
}

type Cost struct {
	USD        float64
	Confidence pricing.Confidence
	Billing    Billing
	// Model is the normalised id the rate was found under, which can differ
	// from what the agent recorded when an alias resolved it.
	Model             string
	RateNewerThanCall bool
}

// zero USD without a rate means unknown and must be counted separately from free usage
func (c Cost) Priced() bool { return c.Confidence != pricing.ConfidenceUnpriced }

func Of(t model.Turn, tbl *pricing.Table) Cost {
	id := pricing.Normalize(t.Model)
	c := Cost{Model: id, Billing: classify(t)}
	if t.UnpricedReason != "" || t.Usage.Unclassified > 0 || (t.Credits != nil && t.Usage.IsZero()) {
		return c
	}

	rate, conf, ok := tbl.Lookup(t.Model, t.Provider, t.Timestamp)
	c.Confidence = conf
	if !ok {
		return c
	}
	// Reports group aliases under the model whose rate actually priced the
	// turn. The raw model id remains on Turn for JSON ingestion and filtering.
	if canonical, aliased := tbl.Canonical(t.Model, t.Provider); aliased {
		c.Model = canonical
	}
	if !t.Timestamp.IsZero() && rate.From.After(pricing.DateOf(t.Timestamp)) {
		c.RateNewerThanCall = true
	}

	u := t.Usage
	// The long-context tier keys off the prompt actually sent, which is the
	// whole prompt: fresh input plus everything served from cache.
	ctx := u.ContextTokens
	if ctx == 0 {
		ctx = u.Input + u.CacheRead + u.CacheWrite
	}
	if t.Aggregate {
		// A session total is not a prompt size. Use base rates for this
		// explicitly approximate value rather than inventing a context tier.
		ctx = 0
	}
	rate = rate.ForService(t.ServiceTier)
	in, out, cacheRead, cacheWrite := rate.ForContext(ctx)

	write1h := min(u.CacheWrite1h, u.CacheWrite)
	write5m := u.CacheWrite - write1h
	rate1h := rate.CacheWrite1h
	if rate1h > 0 && rate.TierThreshold > 0 && ctx > rate.TierThreshold && rate.In > 0 && rate.TierIn > 0 {
		rate1h *= rate.TierIn / rate.In
	}
	if rate1h == 0 {
		rate1h = cacheWrite
	}

	c.USD = perMillion(u.Input, in) +
		perMillion(u.Output, out) +
		perMillion(u.CacheRead, cacheRead) +
		perMillion(write5m, cacheWrite) +
		perMillion(write1h, rate1h)
	c.USD *= tierMultiplier(t.ServiceTier)
	return c
}

func tierMultiplier(tier string) float64 {
	switch tier {
	case "batch":
		return 0.5
	default:
		return 1.0
	}
}

func perMillion(tokens int64, rate float64) float64 {
	if tokens <= 0 || rate == 0 {
		return 0
	}
	return float64(tokens) / 1_000_000 * rate
}
