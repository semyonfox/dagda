package plans

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func cfg() Config {
	return Config{Subscriptions: []Subscription{
		{Agent: "codex", Name: "ChatGPT", MonthlyUSD: 100},
		{Agent: "claude", Name: "Claude Pro", MonthlyUSD: 20},
	}}
}

func near(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.005 {
		t.Errorf("got %.4f, want %.4f", got, want)
	}
}

func mustCharges(t *testing.T, c Config, from, to string, agents []string) []Charge {
	t.Helper()
	got, err := c.ChargesFor(from, to, agents)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A full calendar month costs exactly the monthly fee, with no averaging error.
func TestFullMonthIsExactlyTheFee(t *testing.T) {
	c := mustCharges(t, cfg(), "2026-08-01", "2026-08-31", nil)
	near(t, Total(c), 120)
}

// Partial windows prorate against that month's own length, not an average, so
// the same 27 days cost differently in February and August.
func TestProrationUsesTheRealMonthLength(t *testing.T) {
	aug := mustCharges(t, cfg(), "2026-08-01", "2026-08-27", nil)
	near(t, Total(aug), 120*27/31.0)

	feb := mustCharges(t, cfg(), "2026-02-01", "2026-02-27", nil)
	near(t, Total(feb), 120*27/28.0)

	if Total(aug) >= Total(feb) {
		t.Error("27 days of August should cost less than 27 days of February")
	}
}

// A window spanning a month boundary charges each part at its own month length.
func TestWindowAcrossMonths(t *testing.T) {
	c := mustCharges(t, cfg(), "2026-07-30", "2026-08-02", nil)
	// 2 days of July (31) + 2 days of August (31)
	near(t, Total(c), 120*2/31.0+120*2/31.0)
}

func TestChargesCountEveryDayWhenMidnightIsSkipped(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
	// clocks go from 23:59 on the 5th to 01:00 on the 6th
	c := Config{Subscriptions: []Subscription{{Agent: "claude", MonthlyUSD: 30}}}
	for _, window := range [][2]string{{"2026-09-05", "2026-09-06"}, {"2026-09-06", "2026-09-07"}} {
		got := mustCharges(t, c, window[0], window[1], nil)
		if len(got) != 1 || got[0].Days != 2 {
			t.Errorf("%v charged %+v, want 2 days", window, got)
			continue
		}
		near(t, got[0].USD, 2)
	}
}

func TestAgentFilterRestrictsPlans(t *testing.T) {
	c := mustCharges(t, cfg(), "2026-08-01", "2026-08-31", []string{"claude"})
	if len(c) != 1 || c[0].Agent != "claude" {
		t.Fatalf("charges = %+v, want only claude", c)
	}
	near(t, Total(c), 20)
}

func TestSubscriptionDateBounds(t *testing.T) {
	c := Config{Subscriptions: []Subscription{
		{Agent: "codex", Name: "ChatGPT", MonthlyUSD: 100, From: "2026-08-15"},
	}}
	charges := mustCharges(t, c, "2026-08-01", "2026-08-31", nil)
	near(t, Total(charges), 100*17/31.0) // 15th..31st inclusive

	before := mustCharges(t, c, "2026-07-01", "2026-07-31", nil)
	if len(before) != 0 {
		t.Errorf("charged %+v for a window before the plan started", before)
	}
}

func TestLoadMissingAndMalformedConfig(t *testing.T) {
	// cron and containers can run with no home at all
	t.Setenv("DAGDA_PLANS_FILE", "")
	testhome.Set(t, "")
	if c, err := Load(); err != nil || !c.Empty() {
		t.Errorf("no home: got %+v, %v", c, err)
	}

	t.Setenv("DAGDA_PLANS_FILE", filepath.Join(t.TempDir(), "nope.json"))
	if c, err := Load(); err != nil || !c.Empty() || len(c.Payments) > 0 {
		t.Errorf("missing plans file: got %+v, %v", c, err)
	}

	bad := filepath.Join(t.TempDir(), "plans.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAGDA_PLANS_FILE", bad)
	if _, err := Load(); err == nil {
		t.Error("malformed plans file loaded")
	}
}

func TestZeroFeeEntriesDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.json")
	body := `{"subscriptions":[{"agent":"codex","monthly_usd":0},{"agent":"","monthly_usd":9},{"agent":"claude","monthly_usd":20}]}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAGDA_PLANS_FILE", path)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Subscriptions) != 1 || c.Subscriptions[0].Agent != "claude" {
		t.Errorf("subscriptions = %+v, want only the claude entry", c.Subscriptions)
	}
}

func TestSubscriptionRejectsBrokenBounds(t *testing.T) {
	for _, body := range []string{
		`{"subscriptions":[{"agent":"codex","name":"ChatGPT","monthly_usd":20,"from":"2026-02-31"}]}`,
		`{"subscriptions":[{"agent":"codex","name":"ChatGPT","monthly_usd":20,"until":"2026-13-01"}]}`,
		`{"subscriptions":[{"agent":"codex","name":"ChatGPT","monthly_usd":20,"from":"2026-09-01","until":"2026-08-01"}]}`,
		`{"subscriptions":[{"agent":"codex","name":"ChatGPT","monthly_usd":-20}]}`,
	} {
		path := filepath.Join(t.TempDir(), "plans.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DAGDA_PLANS_FILE", path)
		if _, err := Load(); err == nil {
			t.Fatalf("loaded %s", body)
		}
	}

	cfg := Config{Subscriptions: []Subscription{{Agent: "codex", Name: "ChatGPT", MonthlyUSD: 3100, From: "2026-02-31"}}}
	if _, err := cfg.ChargesFor("2026-08-01", "2026-08-31", nil); err == nil {
		t.Fatal("an impossible from date was ignored and August was billed")
	}
}
