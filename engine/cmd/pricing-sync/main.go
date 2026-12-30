// ADR-0001
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/pricing"
)

type dataset struct {
	Schedules  map[string]pricing.Schedule `json:"schedules,omitempty"`
	Schema     int                         `json:"schema"`
	Updated    pricing.Date                `json:"updated"`
	Sources    []string                    `json:"sources,omitempty"`
	Models     map[string]*pricing.Model   `json:"models"`
	ByProvider map[string]*pricing.Model   `json:"by_provider,omitempty"`
	Aliases    map[string]string           `json:"aliases,omitempty"`
}

// Sanity bounds in USD per 1M tokens. Anything outside is a units bug upstream
// (per-1K quoted as per-1M, say) and is dropped rather than shipped.
const (
	minRate = 0.0
	maxRate = 10_000.0
)

func main() {
	var (
		out       = flag.String("out", "internal/pricing/data/pricing.json", "dataset path to write")
		src       = flag.String("source", modelsDevURL, "models.dev API url, or a local file path for offline runs")
		asOf      = flag.String("as-of", "", "effective date to stamp new rates with (default: today)")
		dryRun    = flag.Bool("dry-run", false, "report what would change without writing")
		backfillF = flag.String("backfill", "", "schema-1 pricing_data.json to date-stamp existing rates from (implies -as-of, skips the network)")
		speedSrc  = flag.String("speed-source", liteLLMURL, "LiteLLM price list for OpenAI priority and ultrafast cards, a local path, or empty to keep the published ones")
	)
	flag.Parse()

	effective := pricing.DateOf(time.Now())
	if *asOf != "" {
		d, err := pricing.ParseDate(*asOf)
		if err != nil {
			fatal("bad -as-of %q: %v", *asOf, err)
		}
		effective = d
	}

	if *backfillF != "" {
		if *asOf == "" {
			fatal("-backfill requires -as-of YYYY-MM-DD (the snapshot's date)")
		}
		runBackfill(*out, *backfillF, effective, *dryRun)
		return
	}

	raw, err := fetch(*src)
	if err != nil {
		fatal("%v", err)
	}
	var providers map[string]mdProvider
	if err := json.Unmarshal(raw, &providers); err != nil {
		fatal("models.dev returned invalid JSON: %v", err)
	}
	if len(providers) == 0 {
		fatal("models.dev returned an empty payload; refusing to overwrite the dataset")
	}

	next := build(providers, effective)
	if len(next.Models) == 0 {
		fatal("transformed dataset is empty; refusing to overwrite the dataset")
	}
	prev := readExisting(*out)
	speedRaw, err := []byte(nil), error(nil)
	if *speedSrc != "" {
		speedRaw, err = fetch(*speedSrc)
	}
	attached := 0
	if *speedSrc != "" && err == nil {
		attached, err = attachSpeedRates(next, speedRaw)
		if err == nil {
			next.Sources = append(next.Sources, liteLLMURL)
		}
	}
	if *speedSrc == "" || err != nil {
		if err != nil {
			warnf("speed cards: %v; keeping the published ones", err)
		}
		carrySpeedRates(prev, next)
	}
	changes := sync(prev, next, effective)
	if speedRaw != nil {
		if n, err := addSnapshots(next, speedRaw); err != nil {
			warnf("dated snapshots: %v", err)
		} else if n > 0 {
			fmt.Printf("%d dated snapshots added\n", n)
		}
	}

	report(changes)
	if *dryRun {
		fmt.Println("\n(dry run — nothing written)")
		return
	}
	if err := write(*out, next); err != nil {
		fatal("write %s: %v", *out, err)
	}
	fmt.Printf("\nWrote %s — %d models, %d provider-keyed, %d aliases, %d speed cards (effective %s)\n",
		*out, len(next.Models), len(next.ByProvider), len(next.Aliases), attached, effective)
}

func runBackfill(out, snapshot string, asOf pricing.Date, dryRun bool) {
	ds := readExisting(out)
	if ds == nil {
		fatal("could not read the existing dataset at %s", out)
	}
	moved, rejected, ambiguous, err := backfill(ds, snapshot, asOf)
	if err != nil {
		fatal("%v", err)
	}
	fmt.Printf("backfill from %s (as of %s)\n", snapshot, asOf)
	fmt.Printf("  %d rates dated back to %s (snapshot agrees with the current first-party rate)\n", moved, asOf)
	fmt.Printf("  %d rejected as reseller prices the old alphabetical sync mistakenly recorded\n", rejected)
	fmt.Printf("  %d left alone as ambiguous\n", ambiguous)
	if dryRun {
		fmt.Println("\n(dry run — nothing written)")
		return
	}
	if err := write(out, ds); err != nil {
		fatal("write %s: %v", out, err)
	}
	fmt.Printf("\nWrote %s\n", out)
}

func fetch(src string) ([]byte, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return os.ReadFile(src)
	}
	req, err := http.NewRequest("GET", src, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dagda-pricing-sync")
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w (this tool is maintainer-only and needs network access; the existing dataset is untouched)", src, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned HTTP %d", src, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func readExisting(path string) *dataset {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var ds dataset
	if err := json.Unmarshal(raw, &ds); err != nil {
		return nil
	}
	return &ds
}

func report(changes []change) {
	var added, changed int
	var changedList []change
	for _, c := range changes {
		switch c.kind {
		case "new":
			added++
		case "changed":
			changed++
			changedList = append(changedList, c)
		}
	}
	fmt.Printf("%d new models, %d price changes\n", added, changed)
	sort.Slice(changedList, func(i, j int) bool { return changedList[i].model < changedList[j].model })
	for _, c := range changedList {
		fmt.Printf("  ~ %-34s %s -> %s\n", c.model, c.from, c.to)
	}
}

func write(path string, ds *dataset) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	buf, err := json.MarshalIndent(ds, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(buf, '\n'), 0o644)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "pricing-sync: "+format+"\n", args...)
	os.Exit(1)
}
