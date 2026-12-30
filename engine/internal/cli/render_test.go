package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func TestTableColumnsAlign(t *testing.T) {
	th := theme{on: false}
	tbl := newTable(th,
		column{title: "NAME", align: alignLeft},
		column{title: "A", align: alignRight},
		column{title: "B", align: alignRight},
	)
	tbl.add(plain("short"), plain("1"), plain("22"))
	tbl.add(plain("a-much-longer-name"), plain("333333"), plain("4"))
	tbl.add(plain("nested"), plain("55"), plain("6"))

	var buf bytes.Buffer
	tbl.render(&buf)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")

	var width int
	for i, ln := range lines {
		if i == 1 || i == len(lines)-1 {
			continue
		}
		w := displayWidth(ln)
		if width == 0 {
			width = w
		} else if w != width {
			t.Errorf("line %d width %d, want %d\n%q", i, w, width, ln)
		}
	}
}

func TestColorDoesNotDisturbAlignment(t *testing.T) {
	build := func(on bool) string {
		th := theme{on: on}
		tbl := newTable(th, column{title: "A", align: alignLeft}, column{title: "B", align: alignRight})
		tbl.add(plain("x"), styled("$1.00", th.money))
		tbl.add(plain("yyyy"), styled("$22.00", th.money))
		var buf bytes.Buffer
		tbl.render(&buf)
		return buf.String()
	}
	plainOut, colorOut := build(false), build(true)
	pl := strings.Split(strings.TrimRight(plainOut, "\n"), "\n")
	cl := strings.Split(strings.TrimRight(colorOut, "\n"), "\n")
	for i := range pl {
		if displayWidth(pl[i]) != displayWidth(cl[i]) {
			t.Errorf("line %d: plain width %d, coloured width %d", i, displayWidth(pl[i]), displayWidth(cl[i]))
		}
	}
}

func TestDisplayWidth(t *testing.T) {
	for in, want := range map[string]int{
		"abc":               3,
		"":                  0,
		"\x1b[1mabc\x1b[0m": 3,
		"日本語":               6,
		"a日":                3,
		"cafe\u0301":        4,
		"👩\u200d👩\u200d👧":   2, // three emoji joined into one
		"❤\ufe0f":           2, // a text symbol asked to draw as emoji
		"🇮🇪":                2,
	} {
		if got := displayWidth(in); got != want {
			t.Errorf("displayWidth(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("verylongmodelname-v2", 10); !strings.HasPrefix(got, "very") || displayWidth(got) != 10 {
		t.Errorf("truncate = %q, want the head preserved at 10 cells", got)
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate widened a short string to %q", got)
	}
	for in, want := range map[string]string{
		"ab👩\u200d👩\u200d👧cd":  "ab…", // two cells, but only one is left
		"cafe\u0301s":          "caf…",
		"cafe\u0301":           "cafe\u0301",
		"日本語":                  "日…",
		"\x1b[1mabcdef\x1b[0m": "\x1b[1mabc…\x1b[0m",
	} {
		if got := truncate(in, 4); got != want {
			t.Errorf("truncate(%q, 4) = %q, want %q", in, got, want)
		}
	}
}

func TestTimelineLimitKeepsTheLatestRows(t *testing.T) {
	rep := &report.Report{
		MatchedTurns: 3,
		Totals:       report.Totals{Cost: 7, Turns: 3},
		Series: []report.Bucket{
			{Key: "2026-08-01", Cost: 1, Turns: 1},
			{Key: "2026-08-02", Cost: 2, Turns: 1},
			{Key: "2026-08-03", Cost: 4, Turns: 1},
		},
	}
	var out bytes.Buffer
	render(&out, "daily", rep, 2, false, false, true, nil, false)
	text := out.String()
	if strings.Contains(text, "2026-08-01") || !strings.Contains(text, "2026-08-02") || !strings.Contains(text, "2026-08-03") {
		t.Fatalf("daily --limit kept the oldest days:\n%s", text)
	}

	ranked := &report.Report{
		MatchedTurns: 2,
		ByModel: []report.Bucket{
			{Key: "dear", Cost: 9, Turns: 1},
			{Key: "cheap", Cost: 1, Turns: 1},
		},
	}
	out.Reset()
	render(&out, "model", ranked, 1, false, false, true, nil, false)
	if !strings.Contains(out.String(), "dear") || strings.Contains(out.String(), "cheap") {
		t.Fatalf("model --limit dropped the top row:\n%s", out.String())
	}
}

func TestProjectRowLabelUsesCollisionSafeReportLabel(t *testing.T) {
	b := report.Bucket{Key: "/missing/personal/api", Label: "personal/api"}
	if got := rowLabel("project", b); got != "personal/api" {
		t.Errorf("project row label = %q, want collision-safe label", got)
	}
	if got := rowLabel("project", report.Bucket{Key: `C:\Users\u\repo`}); got != "repo" {
		t.Errorf("windows fallback label = %q, want repo", got)
	}
}

func TestProjectRenderStaysFlatUntilDetailIsRequested(t *testing.T) {
	flat := &report.Report{
		ByProject: []report.Bucket{{Key: "/missing/personal/api", Label: "personal/api", Models: []string{"model-a"}}},
	}
	var out bytes.Buffer
	render(&out, "project", flat, 0, false, false, true, nil, false)
	if strings.Contains(out.String(), "MODELS") || strings.Contains(out.String(), "model-a") {
		t.Errorf("flat project output included model detail:\n%s", out.String())
	}

	detailed := &report.Report{
		ByProject: []report.Bucket{{
			Key: "/missing/personal/api", Label: "personal/api",
			Breakdown: []report.Bucket{{Key: "/missing/work/api", Label: "work/api"}},
		}},
		GroupBy: []report.Dimension{report.DimProject},
	}
	out.Reset()
	render(&out, "project", detailed, 0, false, false, true, nil, false)
	if !strings.Contains(out.String(), "- work/api") {
		t.Errorf("nested project output omitted collision-safe label:\n%s", out.String())
	}
}

func TestProjectRenderDoesNotTruncateLongCollisionSafeLabels(t *testing.T) {
	left := "a/this-is-a-very-long-common-parent-directory/api"
	right := "b/this-is-a-very-long-common-parent-directory/api"
	flat := &report.Report{ByProject: []report.Bucket{{Key: "/" + left, Label: left}, {Key: "/" + right, Label: right}}}
	var out bytes.Buffer
	render(&out, "project", flat, 0, false, false, true, nil, false)
	if !strings.Contains(out.String(), left) || !strings.Contains(out.String(), right) {
		t.Errorf("top-level project labels were truncated:\n%s", out.String())
	}

	detailed := &report.Report{
		ByProject: []report.Bucket{{
			Key: "/parent", Label: "parent",
			Breakdown: []report.Bucket{{Key: "/" + left, Label: left}, {Key: "/" + right, Label: right}},
		}},
		GroupBy: []report.Dimension{report.DimProject},
	}
	out.Reset()
	render(&out, "project", detailed, 0, false, false, true, nil, false)
	if !strings.Contains(out.String(), "- "+left) || !strings.Contains(out.String(), "- "+right) {
		t.Errorf("nested project labels were truncated:\n%s", out.String())
	}
}

func TestNarrowProjectColumnsKeepBothEnds(t *testing.T) {
	t.Setenv("COLUMNS", "75")
	left := "a/é/this-is-a-very-long-common-parent-directory/東/east"
	right := "b/é/this-is-a-very-long-common-parent-directory/西/west"
	projects := []report.Bucket{{Key: "/" + left, Label: left}, {Key: "/" + right, Label: right}}
	for _, grouped := range []bool{false, true} {
		rep := &report.Report{ByProject: projects}
		if grouped {
			rep = &report.Report{Series: []report.Bucket{{Key: "2026-12-29", Breakdown: projects}}, GroupBy: []report.Dimension{report.DimProject}}
		}
		cmd := "project"
		if grouped {
			cmd = "daily"
		}
		var out bytes.Buffer
		render(&out, cmd, rep, 0, false, false, true, nil, true)
		for _, want := range []string{"a/", "b/", "é", "/east", "/west", "…"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s missing %q in narrow project column:\n%s", cmd, want, out.String())
			}
		}
	}
}

func TestNeededDecimals(t *testing.T) {
	for v, want := range map[float64]int{
		1.0: 2, 6.0: 2, 0.25: 2, 0.625: 3, 0.02: 2, 0.0075: 4, 0: 2,
	} {
		if got := neededDecimals(v); got != want {
			t.Errorf("neededDecimals(%v) = %d, want %d", v, got, want)
		}
	}
}

func TestDescribeChange(t *testing.T) {
	cut := describeChange(rateOf(6.0), rateOf(1.2))
	if cut != "then 80% cut" {
		t.Errorf("describeChange 6.00 -> 1.20 = %q, want \"then 80%% cut\"", cut)
	}
	rise := describeChange(rateOf(10.0), rateOf(15.0))
	if rise != "then 50% rise" {
		t.Errorf("describeChange 10 -> 15 = %q, want \"then 50%% rise\"", rise)
	}
}

func TestRenderPriceHandlesEmptyRateHistory(t *testing.T) {
	tbl := &pricing.Table{Models: map[string]*pricing.Model{
		"empty": {ID: "empty"},
	}}
	var buf bytes.Buffer
	if renderPrice(&buf, theme{on: false}, tbl, "empty") {
		t.Error("empty rate history rendered as priced")
	}
	if !strings.Contains(buf.String(), "no rate on file") {
		t.Errorf("output = %q, want no-rate warning", buf.String())
	}
}

func TestMoneyAndTokenFormatting(t *testing.T) {
	for v, want := range map[float64]string{
		0: "$0.00", 0.0001: "$0.0001", 12.5: "$12.50", 8496.97: "$8,496.97",
	} {
		if got := money(v); got != want {
			t.Errorf("money(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[int64]string{
		0: "0", 812: "812", 60645: "60.6K", 1_500_000: "1.5M", 21_870_000_000: "21.87B",
	} {
		if got := tokens(v); got != want {
			t.Errorf("tokens(%d) = %q, want %q", v, got, want)
		}
	}
}

func rateOf(out float64) pricing.Rate { return pricing.Rate{Out: out} }

// A table wider than the terminal narrows its text columns rather than
// wrapping, and never touches a date or a figure.
func TestTableFitsTerminalWidth(t *testing.T) {
	th := theme{on: false}
	build := func() *table {
		tbl := newTable(th,
			column{title: "DATE", align: alignLeft},
			column{title: "PROJECT", align: alignLeft},
			column{title: "TOTAL", align: alignRight},
		)
		tbl.add(plain("2026-10-09"), plain("a-very-long-nested-project-directory-name"), plain("1,558,300"))
		return tbl
	}
	t.Setenv("COLUMNS", "")
	var full bytes.Buffer
	build().render(&full)
	if !strings.Contains(full.String(), "a-very-long-nested-project-directory-name") {
		t.Fatalf("output to a buffer was fitted:\n%s", full.String())
	}

	t.Setenv("COLUMNS", "50")
	var narrow bytes.Buffer
	build().render(&narrow)
	for _, ln := range strings.Split(strings.TrimRight(narrow.String(), "\n"), "\n") {
		if displayWidth(ln) >= 50 {
			t.Errorf("line exceeds the terminal at %d cells: %q", displayWidth(ln), ln)
		}
	}
	for _, want := range []string{"2026-10-09", "1,558,300", "…"} {
		if !strings.Contains(narrow.String(), want) {
			t.Errorf("missing %q in fitted table:\n%s", want, narrow.String())
		}
	}
}

func TestRenderPriceMarksAnnouncedRateAsScheduled(t *testing.T) {
	tbl := &pricing.Table{Models: map[string]*pricing.Model{
		"m": {ID: "m", FirstParty: true, Rates: []pricing.Rate{
			{From: pricing.MustParseDate("2026-01-01"), In: 2, Out: 10},
			{From: pricing.MustParseDate("2999-01-01"), In: 4, Out: 20},
		}},
	}}
	var buf bytes.Buffer
	renderPrice(&buf, theme{on: false}, tbl, "m")
	lines := strings.Split(buf.String(), "\n")
	var now, later string
	for _, l := range lines {
		if strings.Contains(l, "2026-01-01") {
			now = l
		}
		if strings.Contains(l, "2999-01-01") {
			later = l
		}
	}
	if !strings.Contains(now, "current") || !strings.Contains(later, "scheduled") || strings.Contains(later, "current") {
		t.Errorf("rate markers wrong:\n%s", buf.String())
	}
}

// A squeezed model column drops the vendor before the version, because the
// version is what tells two rows apart.
func TestNarrowModelColumnKeepsVersionOverVendor(t *testing.T) {
	big := model.Usage{Input: 104_603, Output: 1_036_409, CacheWrite: 3_630_651, CacheRead: 359_796_843}
	rep := &report.Report{ByModel: []report.Bucket{
		{Key: "claude-opus-5-5", Usage: big, Turns: 1, Cost: 0.8, FirstUsed: "2026-11-05", LastUsed: "2026-11-14"},
		{Key: "anthropic/claude-haiku-5-5", Usage: big, Turns: 1, Cost: 0.1, FirstUsed: "2026-11-05", LastUsed: "2026-11-05"},
		{Key: "gpt-6.1-sol", Usage: big, Turns: 1, Cost: 0.1, FirstUsed: "2026-11-08", LastUsed: "2026-11-08"},
	}}
	t.Setenv("COLUMNS", "110")
	var out bytes.Buffer
	render(&out, "model", rep, 0, false, false, false, nil, false)
	for _, want := range []string{"opus-5-5 ", "haiku-5-5 ", "gpt-6.1-sol", "2026-11-14"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in narrow model table:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "claude-o") {
		t.Errorf("vendor kept over version:\n%s", out.String())
	}
}

func TestUnpricedModelRowIsNotShownAsFree(t *testing.T) {
	rep := &report.Report{ByModel: []report.Bucket{
		{Key: "claude-opus-5-5", Turns: 1, Cost: 0.8},
		{Key: "claude-zeta-9", Turns: 2, Unpriced: 2},
		{Key: "mixed", Turns: 2, Unpriced: 1, Cost: 0.4},
	}}
	var out bytes.Buffer
	render(&out, "model", rep, 0, false, false, true, nil, false)
	if !strings.Contains(out.String(), "claude-zeta-9") {
		t.Fatalf("model rows not rendered:\n%s", out.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		switch {
		case strings.Contains(line, "claude-zeta-9"):
			if !strings.Contains(line, "unpriced") || strings.Contains(line, "$0.00") {
				t.Errorf("unpriced row = %q", line)
			}
		case strings.Contains(line, "mixed"), strings.Contains(line, "claude-opus-5-5"):
			if strings.Contains(line, "unpriced") {
				t.Errorf("priced row marked unpriced: %q", line)
			}
		}
	}
}

func TestAllUnpricedTotalIsNotShownAsFree(t *testing.T) {
	rep := &report.Report{ByModel: []report.Bucket{
		{Key: "zeta-a", Turns: 1, Unpriced: 1},
		{Key: "zeta-b", Turns: 2, Unpriced: 2},
	}}
	var out bytes.Buffer
	render(&out, "model", rep, 0, false, false, true, nil, false)
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "Total") && !strings.Contains(line, "Total cost") && (strings.Contains(line, "$0.00") || !strings.Contains(line, "unpriced")) {
			t.Fatalf("total = %q, want unpriced", line)
		}
	}
	if !strings.Contains(out.String(), "Total") {
		t.Fatalf("no total row:\n%s", out.String())
	}
}
