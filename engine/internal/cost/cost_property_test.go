package cost

import (
	"math"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func TestCostMatchesTheHandFormulaForEachBucket(t *testing.T) {
	tokens := []int64{0, 1, 999, 1_000_000}
	for _, n := range tokens {
		turn := model.Turn{
			Model: "m1", Timestamp: at("2026-06-01"),
			Usage: model.Usage{Input: n, Output: n, CacheRead: n, CacheWrite: n, CacheWrite1h: n * 2 / 5},
		}
		got := Of(turn, table())
		write1h := n * 2 / 5
		write5m := n - write1h
		want := float64(n)/1e6*10 + float64(n)/1e6*100 + float64(n)/1e6*1 + float64(write5m)/1e6*12.5 + float64(write1h)/1e6*20
		near(t, got.USD, want)
		if got.USD < 0 || math.IsNaN(got.USD) || math.IsInf(got.USD, 0) {
			t.Fatalf("n=%d cost %v", n, got.USD)
		}
	}
}

func TestNegativeTokensDoNotCreditTheBill(t *testing.T) {
	got := Of(model.Turn{
		Model: "m1", Timestamp: at("2026-06-01"),
		Usage: model.Usage{Input: 1_000_000, Output: -500_000, CacheRead: -1, CacheWrite: 1_000_000, CacheWrite1h: -10},
	}, table())
	near(t, got.USD, 22.5)

	bothNegative := Of(model.Turn{
		Model: "m1", Timestamp: at("2026-06-01"),
		Usage: model.Usage{CacheWrite: -5, CacheWrite1h: -10},
	}, table())
	near(t, bothNegative.USD, 0)
}

func TestAliasAndTransportPrefixShareTheCanonicalRate(t *testing.T) {
	tbl := table()
	tbl.Aliases["masked-model"] = "m1"
	base := Of(model.Turn{Model: "m1", Timestamp: at("2026-06-01"), Usage: model.Usage{Output: 2_000_000}}, tbl)
	for _, name := range []string{"M1", "openrouter/m1", "models/m1:latest", "masked-model", "m1:20260301"} {
		got := Of(model.Turn{Model: name, Timestamp: at("2026-06-01"), Usage: model.Usage{Output: 2_000_000}}, tbl)
		if got.Model != "m1" {
			t.Errorf("%q resolved to %q", name, got.Model)
		}
		near(t, got.USD, base.USD)
	}
	near(t, base.USD, 200)
}

func TestBatchHalvesEveryBucketTogether(t *testing.T) {
	usage := model.Usage{Input: 2_000_000, Output: 500_000, CacheRead: 4_000_000, CacheWrite: 1_000_000, CacheWrite1h: 250_000}
	std := Of(model.Turn{Model: "m1", Timestamp: at("2026-06-01"), Usage: usage}, table())
	batch := Of(model.Turn{Model: "m1", Timestamp: at("2026-06-01"), ServiceTier: "batch", Usage: usage}, table())
	near(t, batch.USD, std.USD/2)
}

func FuzzCostStaysFinite(f *testing.F) {
	f.Add("m1", int64(1_000_000), int64(1_000_000), int64(1_000_000), int64(1_000_000), int64(400_000))
	f.Add("no-such-model", int64(5), int64(-5), int64(0), int64(0), int64(0))
	f.Add("openrouter/m1:latest", int64(0), int64(0), int64(0), int64(0), int64(9))
	f.Fuzz(func(t *testing.T, name string, in, out, read, write, write1h int64) {
		got := Of(model.Turn{
			Model: name, Provider: "vendor", Timestamp: at("2026-06-01"),
			Usage: model.Usage{Input: in, Output: out, CacheRead: read, CacheWrite: write, CacheWrite1h: write1h},
		}, table())
		if math.IsNaN(got.USD) || math.IsInf(got.USD, 0) || got.USD < 0 {
			t.Fatalf("cost %v for %q %+v", got.USD, name, got)
		}
		if name == "no-such-model" && got.Priced() {
			t.Fatal("unknown model was priced")
		}
	})
}

func TestNegativeInputDoesNotLowerTheContextTier(t *testing.T) {
	tbl := table()
	rate := &tbl.Models["m1"].Rates[0]
	rate.TierThreshold = 299_500
	rate.TierCacheRead = 5
	got := Of(model.Turn{
		Model: "m1", Timestamp: at("2026-06-01"),
		Usage: model.Usage{Input: -1_000, CacheRead: 300_000},
	}, tbl)
	near(t, got.USD, 1.5)
}

func TestUnknownModelIsNotAZeroPrice(t *testing.T) {
	got := Of(model.Turn{Model: "missing", Timestamp: at("2026-06-01"), Usage: model.Usage{Output: 1_000_000}}, table())
	if got.Priced() || got.Confidence != pricing.ConfidenceUnpriced || got.USD != 0 {
		t.Fatalf("unknown model %+v", got)
	}
}
