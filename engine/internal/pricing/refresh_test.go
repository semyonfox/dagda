package pricing

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/testhome"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLoadAutomaticallyRefreshesPrices(t *testing.T) {
	const cached = `{"schema":2,"updated":"2099-01-01","models":{"fixture-model":{"rates":[{"from":"2099-01-01","in":2,"out":10}]}}}`
	const fresh = `{"schema":2,"updated":"2099-01-02","models":{"fixture-model":{"rates":[{"from":"2099-01-01","in":2,"out":10},{"from":"2099-01-02","in":1,"out":5}]},"fixture-new":{"rates":[{"from":"2099-01-02","in":1,"out":4}]}},"aliases":{"fixture-new-latest":"fixture-new"}}`
	for _, tc := range []struct {
		name     string
		body     string
		status   int
		offline  bool
		recent   bool
		override bool
		wantNew  bool
		wantOut  float64
	}{
		{name: "new models and changed rates", body: fresh, status: http.StatusOK, wantNew: true, wantOut: 5},
		{name: "daily cache", recent: true, wantOut: 10},
		{name: "offline cache", offline: true, wantOut: 10},
		{name: "unavailable feed", status: http.StatusServiceUnavailable, wantOut: 10},
		{name: "invalid feed", body: `{`, status: http.StatusOK, wantOut: 10},
		{name: "older feed", body: strings.ReplaceAll(cached, "2099-01-01", "2098-01-01"), status: http.StatusOK, wantOut: 10},
		{name: "user override", body: fresh, status: http.StatusOK, override: true, wantNew: true, wantOut: 99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CACHE_HOME", dir)
			t.Setenv("LOCALAPPDATA", dir)
			testhome.Set(t, dir)
			t.Setenv("DAGDA_OFFLINE", "")
			if tc.offline {
				t.Setenv("DAGDA_OFFLINE", "1")
			}
			overridePath := filepath.Join(dir, "override.json")
			t.Setenv("DAGDA_PRICING_FILE", overridePath)
			if tc.override {
				if err := os.WriteFile(overridePath, []byte(`{"models":{"fixture-model":{"rates":[{"from":"2099-01-01","out":99}]}}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			path := cachePath()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(cached), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path+".checked", nil, 0600); err != nil {
				t.Fatal(err)
			}
			if !tc.recent {
				old := time.Now().Add(-25 * time.Hour)
				if err := os.Chtimes(path+".checked", old, old); err != nil {
					t.Fatal(err)
				}
			}

			reset := func() {
				once = sync.Once{}
				loaded, loadErr = nil, nil
			}
			reset()
			t.Cleanup(reset)
			transport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = transport })
			calls := 0
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.String() != publishedPrices {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})

			for range 2 {
				tbl, err := Load()
				if err != nil {
					t.Fatal(err)
				}
				rate, _, ok := tbl.Lookup("fixture-model", "", day("2099-01-02"))
				if !ok || rate.Out != tc.wantOut {
					t.Fatalf("output rate = %v, priced = %v; want %v", rate.Out, ok, tc.wantOut)
				}
				_, confidence, priced := tbl.Lookup("fixture-new-latest", "", day("2099-01-02"))
				if priced != tc.wantNew || !priced && confidence != ConfidenceUnpriced {
					t.Fatalf("new model priced = %v, confidence = %v; want priced = %v", priced, confidence, tc.wantNew)
				}
				reset()
			}
			wantCalls := 1
			if tc.offline || tc.recent {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatalf("got %d requests across two loads, want %d", calls, wantCalls)
			}
		})
	}
}

func TestCachedDataFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pricing.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	bundled := `{"schema":2,"updated":"2026-09-01","models":{"x":{"rates":[{"from":"2026-09-01","in":1,"out":2}]}}}`
	for _, bad := range []string{`{`, `{"schema":99}`, `{"schema":2,"updated":"2026-08-01","models":{"x":{"rates":[{"from":"2026-08-01","in":1,"out":2}]}}}`, `{"schema":2,"updated":"2026-09-02","models":{"x":null}}`, `{"schema":2,"updated":"2026-09-02","models":{"x":{"rates":[{"from":"2026-09-02","in":2`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if d, err := currentDataset(bundled, path); err != nil || d.updated.String() != "2026-09-01" {
			t.Fatalf("accepted invalid or older cache: %s", bad)
		}
	}
	newer := []byte(`{"schema":2,"updated":"2026-09-02","models":{"x":{"rates":[{"from":"2026-09-02","in":2,"out":3}]}}}`)
	if err := os.WriteFile(path, newer, 0600); err != nil {
		t.Fatal(err)
	}
	d, err := currentDataset(bundled, path)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := d.model("x"); !ok || d.updated.String() != "2026-09-02" || m.Rates[0].In != 2 {
		t.Fatal("newer cache ignored")
	}
	// same size and date, with a price change after a long common prefix
	padded := strings.Repeat(" ", 70_000) + bundled
	changed := strings.Replace(padded, `"out":2`, `"out":4`, 1)
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	d, err = currentDataset(padded, path)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := d.model("x"); !ok || m.Rates[0].Out != 4 {
		t.Fatal("missed a price change late in the cached file")
	}
	t.Setenv("DAGDA_OFFLINE", "1")
	Refresh()
	if _, err := os.Stat(path + ".checked"); !os.IsNotExist(err) {
		t.Fatal("offline refresh attempted a check")
	}
}

func TestRefreshCachesAndThrottles(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, dataJSON)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "prices.json")
	refresh(path, server.URL, server.Client())
	raw, err := os.ReadFile(path)
	if _, ok := parseDataset(raw); err != nil || !ok {
		t.Fatalf("no valid cache: %v", err)
	}
	refresh(path, server.URL, server.Client())
	if calls != 1 {
		t.Fatalf("got %d requests, want 1", calls)
	}
}

func TestRefreshKeepsNewerDataAtRequestedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.json")
	newer := []byte(`{"schema":2,"updated":"9999-12-31","models":{"x":{"rates":[{"from":"9999-12-31","in":1,"out":2}]}}}`)
	if err := os.WriteFile(path, newer, 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, dataJSON)
	}))
	defer server.Close()

	refresh(path, server.URL, server.Client())
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(newer) {
		t.Fatal("refresh replaced a newer dataset at the requested path")
	}
}

func TestRefreshRechecksAfterSixHoursWithETag(t *testing.T) {
	date := Date{2099, 1, 1}
	prices := fileFormat{
		Schema:  SchemaVersion,
		Updated: date,
		Models: map[string]*Model{
			"alpha": {Rates: []Rate{{From: date, In: 2}}},
			"bravo": {Rates: []Rate{{From: date, In: 5}}},
			"gamma": {Rates: []Rate{{From: date, In: 7}}},
		},
		ByProvider: map[string]*Model{"cloud" + providerSep + "bravo": {Rates: []Rate{{From: date, In: 9}}}},
		Aliases:    map[string]string{"newest": "bravo"},
	}
	feed, err := json.MarshalIndent(prices, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	feed = append(feed, '\n')
	var tags []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tags = append(tags, r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(feed)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "prices.json")
	age := func(d time.Duration) {
		old := time.Now().Add(-d)
		if err := os.Chtimes(path+".checked", old, old); err != nil {
			t.Fatal(err)
		}
	}

	refresh(path, server.URL, server.Client())
	age(5 * time.Hour)
	refresh(path, server.URL, server.Client())
	age(7 * time.Hour)
	refresh(path, server.URL, server.Client())

	if len(tags) != 2 || tags[0] != "" || tags[1] != `"v1"` {
		t.Fatalf("requests sent If-None-Match %q, want an unconditional first check and one conditional recheck after 7h", tags)
	}
	check := func(first, last float64) {
		t.Helper()
		d, err := currentDataset(dataJSON, path)
		if err != nil {
			t.Fatal(err)
		}
		table := d.table()
		for id, want := range map[string]float64{"alpha": first, "bravo": 5, "gamma": last} {
			rate, _, ok := table.Lookup(id, "", time.Date(2099, 1, 2, 12, 0, 0, 0, time.UTC))
			if !ok || rate.In != want {
				t.Fatalf("%s input price %g (found %v), want %g", id, rate.In, ok, want)
			}
		}
	}
	check(2, 7)
	// same file length and date, but the keys are no longer in order
	reordered := strings.NewReplacer(`"alpha":`, `"gamma":`, `"gamma":`, `"alpha":`).Replace(string(feed))
	if err := os.WriteFile(path, []byte(reordered), 0600); err != nil {
		t.Fatal(err)
	}
	check(7, 2)
}

// the index is read by hand, so encoding/json has to agree about all of it
func TestIndexedDatasetMatchesTheWholeFile(t *testing.T) {
	want, ok := parseDataset([]byte(dataJSON))
	if !ok {
		t.Fatal("bundled dataset is invalid")
	}
	if len(want.Models) < 100 {
		t.Fatalf("dataset has only %d models, expected the full table", len(want.Models))
	}
	// a different but equivalent file takes the downloaded index path
	for _, raw := range []string{dataJSON, dataJSON + "\n"} {
		tbl := bundledTable(t, raw)
		if tbl.Updated != want.Updated || !reflect.DeepEqual(tbl.Schedules, want.Schedules) {
			t.Fatal("dates or schedules differ")
		}
		for from, to := range want.Aliases {
			if got, ok := tbl.alias(from); !ok || got != to {
				t.Fatalf("alias %q = %q, want %q", from, got, to)
			}
		}
		for id, m := range want.Models {
			sortRates(m)
			if got, ok := tbl.model(id); !ok || !reflect.DeepEqual(got, m) {
				t.Fatalf("%q = %+v, want %+v", id, got, m)
			}
		}
		for key, m := range want.ByProvider {
			sortRates(m)
			provider, id, _ := strings.Cut(key, providerSep)
			if got, ok := tbl.byProvider(provider, id); !ok || !reflect.DeepEqual(got, m) {
				t.Fatalf("%q = %+v, want %+v", key, got, m)
			}
		}
	}
}

func BenchmarkRefreshNotModified(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	path := filepath.Join(b.TempDir(), "prices.json")
	if err := os.WriteFile(path, []byte(dataJSON), 0600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = os.Remove(path + ".checked")
		refresh(path, server.URL, server.Client())
	}
}

func BenchmarkRefreshDownload(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, dataJSON)
	}))
	defer server.Close()
	dir := b.TempDir()
	b.ReportAllocs()
	for b.Loop() {
		path := filepath.Join(dir, "prices.json")
		_ = os.Remove(path)
		_ = os.Remove(path + ".checked")
		refresh(path, server.URL, server.Client())
	}
}
