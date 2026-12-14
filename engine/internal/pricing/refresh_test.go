package pricing

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
	bundled := []byte(`{"schema":2,"updated":"2026-09-01","models":{"x":{"rates":[{"from":"2026-09-01","in":1,"out":2}]}}}`)
	for _, bad := range []string{`{`, `{"schema":99}`, `{"schema":2,"updated":"2026-08-01","models":{"x":{"rates":[{"from":"2026-08-01","in":1,"out":2}]}}}`, `{"schema":2,"updated":"2026-09-02","models":{"x":null}}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if f, err := datasetAt(bundled, path); err != nil || f.Updated.String() != "2026-09-01" {
			t.Fatalf("accepted invalid or older cache: %s", bad)
		}
	}
	newer := []byte(`{"schema":2,"updated":"2026-09-02","models":{"x":{"rates":[{"from":"2026-09-02","in":2,"out":3}]}}}`)
	if err := os.WriteFile(path, newer, 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := datasetAt(bundled, path); err != nil || f.Updated.String() != "2026-09-02" || f.Models["x"].Rates[0].In != 2 {
		t.Fatal("newer cache ignored")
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
		_, _ = w.Write(dataJSON)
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
		_, _ = w.Write(dataJSON)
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
	var tags []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tags = append(tags, r.Header.Get("If-None-Match"))
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(dataJSON)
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
	raw, err := os.ReadFile(path)
	if _, ok := parseDataset(raw); err != nil || !ok {
		t.Fatalf("a 304 lost the cached prices: %v", err)
	}
}

func TestDecodedDatasetFollowsTheDownloadedCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pricing.json")
	want, err := datasetAt(dataJSON, path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := decodedDataset(dataJSON, path)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded dataset differs from the bundled JSON: %v", err)
		}
	}

	bundled := []byte(`{"schema":2,"updated":"2026-09-01","models":{"x":{"rates":[{"from":"2026-09-01","in":1,"out":2}]}}}`)
	for i, in := range []float64{2, 3} {
		newer := `{"schema":2,"updated":"2026-09-0` + strconv.Itoa(i+2) + `","models":{"x":{"rates":[{"from":"2026-09-01","in":` + strconv.FormatFloat(in, 'f', -1, 64) + `,"out":2}]}}}`
		if err := os.WriteFile(path, []byte(newer), 0600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if f, err := decodedDataset(bundled, path); err != nil || f.Models["x"].Rates[0].In != in {
				t.Fatalf("download %d: got %+v, %v", i, f.Models["x"], err)
			}
		}
	}
	if err := os.WriteFile(strings.TrimSuffix(path, ".json")+".table.bin", []byte("not bin"), 0600); err != nil {
		t.Fatal(err)
	}
	if f, err := decodedDataset(bundled, path); err != nil || f.Models["x"].Rates[0].In != 3 {
		t.Fatalf("corrupt cache: got %+v, %v", f.Models["x"], err)
	}
}

func TestPricingCodecRoundTripsEveryField(t *testing.T) {
	var fill func(v reflect.Value, n *int)
	fill = func(v reflect.Value, n *int) {
		*n++
		switch v.Kind() {
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Int, reflect.Int64:
			v.SetInt(int64(*n))
		case reflect.Float64:
			v.SetFloat(float64(*n) + 0.25)
		case reflect.String:
			v.SetString("val-" + strconv.Itoa(*n))
		case reflect.Ptr:
			p := reflect.New(v.Type().Elem())
			fill(p.Elem(), n)
			v.Set(p)
		case reflect.Slice:
			s := reflect.MakeSlice(v.Type(), 2, 2)
			for i := range 2 {
				fill(s.Index(i), n)
			}
			v.Set(s)
		case reflect.Map:
			m := reflect.MakeMap(v.Type())
			for range 2 {
				k := reflect.New(v.Type().Key()).Elem()
				fill(k, n)
				val := reflect.New(v.Type().Elem()).Elem()
				fill(val, n)
				m.SetMapIndex(k, val)
			}
			v.Set(m)
		case reflect.Struct:
			for i := range v.NumField() {
				fill(v.Field(i), n)
			}
		default:
			t.Fatalf("unsupported kind in pricing codec test: %s", v.Kind())
		}
	}

	var want fileFormat
	n := 0
	fill(reflect.ValueOf(&want).Elem(), &n)

	raw := encodeDecodedRecord("test-key", want)
	got, ok := decodeDecodedRecord(raw, "test-key")
	if !ok {
		t.Fatal("decodeDecodedRecord failed on valid payload")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
	if _, ok := decodeDecodedRecord(raw, "wrong-key"); ok {
		t.Fatal("mismatched key must be rejected")
	}
	if _, ok := decodeDecodedRecord(raw[:len(raw)-1], "test-key"); ok {
		t.Fatal("truncated payload must be rejected")
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, err := sourceFiles.ReadFile(name); err != nil {
			t.Fatalf("pricing source file %s is missing from //go:embed sourceFiles in load.go", name)
		}
	}
}

func BenchmarkRefreshNotModified(b *testing.B) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer server.Close()
	path := filepath.Join(b.TempDir(), "prices.json")
	if err := os.WriteFile(path, dataJSON, 0600); err != nil {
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
		_, _ = w.Write(dataJSON)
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
