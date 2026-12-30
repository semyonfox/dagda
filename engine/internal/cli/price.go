package cli

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func cmdPrice(args []string) int {
	fs := flag.NewFlagSet("price", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	noColor := fs.Bool("no-color", false, "")
	models, err := parseFlags(fs, args)
	if err == flag.ErrHelp {
		printHelp("price")
		return 0
	}
	if err != nil {
		return commandError("price", err)
	}
	if len(models) == 0 {
		return commandError("price", fmt.Errorf("price needs a model id, e.g. `dagda price gpt-5.6-luna`"))
	}
	tbl, err := pricing.Load()
	if err != nil {
		return failed(err)
	}
	th := theme{on: colorEnabled(*noColor)}

	code := 0
	for _, q := range models {
		if !renderPrice(os.Stdout, th, tbl, q) {
			code = 1
		}
	}
	io.WriteString(os.Stdout, "\n")
	return code
}

func renderPrice(w io.Writer, th theme, tbl *pricing.Table, query string) bool {
	m, resolved, ok := tbl.Find(query)
	if !ok {
		section(w, th, query)
		io.WriteString(w, "    "+th.warn("!")+"  no rate on file\n")
		io.WriteString(w, "    "+th.dim("·")+"  "+th.dim("usage of this model is reported as unpriced, never estimated")+"\n")
		return false
	}

	heading := m.ID
	if resolved != m.ID {
		heading = fmt.Sprintf("%s  →  %s", query, m.ID)
	}
	section(w, th, heading)
	if len(m.Rates) == 0 {
		io.WriteString(w, "    "+th.warn("!")+"  no rate on file\n")
		io.WriteString(w, "    "+th.dim("·")+"  "+th.dim("usage of this model is reported as unpriced, never estimated")+"\n")
		return false
	}

	src := m.Rates[len(m.Rates)-1].Source
	origin := "reseller"
	if m.FirstParty {
		origin = "first-party"
	}
	if src != "" {
		io.WriteString(w, "    "+th.dim(fmt.Sprintf("priced from %s · %s", src, origin))+"\n\n")
	}

	prec := [4]int{}
	for c, get := range [4]func(pricing.Rate) float64{
		func(r pricing.Rate) float64 { return r.In },
		func(r pricing.Rate) float64 { return r.Out },
		func(r pricing.Rate) float64 { return r.CacheRead },
		func(r pricing.Rate) float64 { return r.CacheWrite },
	} {
		prec[c] = 2
		for _, r := range m.Rates {
			if p := neededDecimals(get(r)); p > prec[c] {
				prec[c] = p
			}
		}
	}

	t := newTable(th,
		column{title: "EFFECTIVE", align: alignLeft},
		column{title: "INPUT", align: alignRight},
		column{title: "OUTPUT", align: alignRight},
		column{title: "CACHE R", align: alignRight},
		column{title: "CACHE W", align: alignRight},
		column{title: "", align: alignLeft},
	)
	// a vendor can announce a price change ahead of time, so the newest rate
	// is not necessarily the one in force today
	today := pricing.DateOf(time.Now())
	current := 0
	for i, r := range m.Rates {
		if !r.From.After(today) {
			current = i
		}
	}
	for i, r := range m.Rates {
		marker := ""
		if i == current {
			marker = "current"
		} else if i > current {
			marker = "scheduled"
		} else if change := describeChange(m.Rates[i], m.Rates[i+1]); change != "" {
			marker = change
		}
		markerCell := styled(marker, th.dim)
		if strings.HasPrefix(marker, "then ") {
			markerCell = styled(marker, th.warn)
		}
		t.add(
			plain(r.From.String()),
			plain(rateAt(r.In, prec[0])), plain(rateAt(r.Out, prec[1])),
			plain(rateAt(r.CacheRead, prec[2])), plain(rateAt(r.CacheWrite, prec[3])),
			markerCell,
		)
	}
	t.render(w)

	last := m.Rates[len(m.Rates)-1]
	for r := &last; r != nil && r.TierThreshold > 0; r = tbl.HigherTier(r, m.ID, time.Now()) {
		io.WriteString(w, "    "+th.dim(fmt.Sprintf(
			"above %s context: input %s · output %s · cache read %s",
			tokens(r.TierThreshold),
			rateAt(r.TierIn, neededDecimals(r.TierIn)),
			rateAt(r.TierOut, neededDecimals(r.TierOut)),
			rateAt(r.TierCacheRead, neededDecimals(r.TierCacheRead))))+"\n")
	}

	if last.Schedule != "" && last.OffPeak != nil {
		off := last.OffPeak
		io.WriteString(w, "    "+th.dim(fmt.Sprintf(
			"peak rates shown; off-peak input %s · output %s · cache read %s",
			rateAt(off.In, neededDecimals(off.In)),
			rateAt(off.Out, neededDecimals(off.Out)),
			rateAt(off.CacheRead, neededDecimals(off.CacheRead))))+"\n")
	}

	if len(m.Rates) == 1 {
		io.WriteString(w, "\n    "+th.dim("·")+"  "+th.dim(
			"only one observation on file — earlier usage is priced at this rate and flagged in reports")+"\n")
	}
	return true
}

func describeChange(from, to pricing.Rate) string {
	if from.Out == 0 || to.Out == 0 {
		return ""
	}
	ratio := to.Out / from.Out
	switch {
	case ratio < 0.995:
		return fmt.Sprintf("then %.0f%% cut", (1-ratio)*100)
	case ratio > 1.005:
		return fmt.Sprintf("then %.0f%% rise", (ratio-1)*100)
	default:
		return "then adjusted"
	}
}

func neededDecimals(v float64) int {
	if v == 0 {
		return 2
	}
	for _, p := range []int{2, 3, 4} {
		if rounded, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', p, 64), 64); math.Abs(rounded-v) < 1e-9 {
			return p
		}
	}
	return 4
}

func rateAt(v float64, decimals int) string {
	if v == 0 {
		return "—"
	}
	return "$" + strconv.FormatFloat(v, 'f', decimals, 64)
}
