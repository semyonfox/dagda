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
	var r model.Record
	r.Set(&t)
	return NewPricer(tbl).Of(&r)
}

// Pricer prices many calls in a row. It remembers the last few rates, since
// calls close together mostly use the same models. It isn't safe to share
// between goroutines.
type Pricer struct {
	tbl        *pricing.Table
	recent     [8]quote
	next, last int
}

type quote struct {
	rateKey
	from, until int64 // the local day it holds for, in Unix seconds
	billing     Billing
	rate        pricing.Rate
	confidence  pricing.Confidence
	canonical   string
	priced      bool
	stale       bool
}

type rateKey struct {
	model, provider, tier, endpoint string
	agent                           model.Agent
}

func NewPricer(tbl *pricing.Table) *Pricer { return &Pricer{tbl: tbl} }

func (p *Pricer) quote(t *model.Record) *quote {
	key := rateKey{t.Model, t.Provider, t.ServiceTier, t.Endpoint, t.Agent}
	at := t.Timestamp.Unix()
	// the endpoint is part of the key because it can decide the billing
	reusable := !t.Timestamp.IsZero()
	if reusable {
		for n := range p.recent {
			i := (p.last + n) % len(p.recent)
			if q := &p.recent[i]; at >= q.from && at < q.until && q.rateKey == key {
				p.last = i
				return q
			}
		}
	}
	q := &quote{rateKey: key, billing: classify(t)}
	rate, confidence, canonical, ok := p.tbl.Resolve(t.Model, t.Provider, t.Timestamp)
	q.confidence, q.canonical, q.priced = confidence, canonical, ok
	if ok {
		q.stale = !t.Timestamp.IsZero() && rate.From.After(pricing.DateOf(t.Timestamp))
		q.rate = rate.ForService(t.ServiceTier)
	}
	if reusable && rate.Schedule == "" {
		_, q.from, q.until = pricing.LocalDay(t.Timestamp)
		p.recent[p.next] = *q
		q = &p.recent[p.next]
		p.last = p.next
		p.next = (p.next + 1) % len(p.recent)
	}
	return q
}

func (p *Pricer) Of(t *model.Record) Cost {
	if t.UnpricedReason != "" || t.Usage.Unclassified > 0 || (t.Credits != nil && t.Usage.IsZero()) {
		return Cost{Billing: classify(t), Model: pricing.Normalize(t.Model)}
	}
	q := p.quote(t)
	c := Cost{Billing: q.billing, Model: q.canonical, Confidence: q.confidence, RateNewerThanCall: q.stale}
	if !q.priced {
		return c
	}
	rate := &q.rate

	u := &t.Usage
	// session totals have no single prompt that can cross a context tier
	var ctx int64
	if rate.TierThreshold > 0 && !t.Aggregate {
		ctx = u.ContextTokens
		if ctx <= 0 {
			ctx = u.PromptTokens()
		}
	}
	in, out, cacheRead, cacheWrite := rate.ForContext(ctx)

	c.USD = perMillion(u.Input, in) +
		perMillion(u.Output, out) +
		perMillion(u.CacheRead, cacheRead)
	if u.CacheWrite > 0 {
		// the one-hour count is part of cache writes, even in a long context
		long := min(max(u.CacheWrite1h, 0), u.CacheWrite)
		c.USD += perMillion(u.CacheWrite-long, cacheWrite)
		if long > 0 {
			price := rate.CacheWrite1h
			if price > 0 && rate.TierThreshold > 0 && ctx > rate.TierThreshold && rate.In > 0 && rate.TierIn > 0 {
				price *= rate.TierIn / rate.In
			}
			if price == 0 {
				price = cacheWrite
			}
			c.USD += perMillion(long, price)
		}
	}
	c.USD *= tierMultiplier(t.ServiceTier) * geoMultiplier(t)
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

// geoMultiplier is Anthropic's 10% premium for US-only inference. It covers
// every token type and stacks with fast mode.
func geoMultiplier(t *model.Record) float64 {
	if t.Provider == "anthropic" && t.InferenceGeo == "us" {
		return 1.1
	}
	return 1.0
}

func perMillion(tokens int64, rate float64) float64 {
	if tokens <= 0 || rate == 0 {
		return 0
	}
	return float64(tokens) / 1_000_000 * rate
}
