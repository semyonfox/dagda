package pricing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const publishedPrices = "https://raw.githubusercontent.com/semyonfox/dagda/main/engine/internal/pricing/data/pricing.json"

func cachePath() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "dagda", "pricing.json")
}

// conditional requests cover failed checks too, so offline usage does not stall on every run
const checkEvery = 6 * time.Hour

func Refresh() {
	if os.Getenv("DAGDA_OFFLINE") == "1" {
		return
	}
	refresh(cachePath(), publishedPrices, &http.Client{Timeout: 3 * time.Second})
}

func refresh(path, url string, client *http.Client) {
	if path == "" {
		return
	}
	if info, err := os.Stat(path + ".checked"); err == nil && time.Since(info.ModTime()) < checkEvery {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	// Throttle failed checks too, so an offline machine does not wait every run.
	_ = os.WriteFile(path+".checked", nil, 0600)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return
	}
	// the tag only means something while the file it describes is still there
	if _, err := os.Stat(path); err == nil {
		if tag, err := os.ReadFile(path + ".etag"); err == nil && len(tag) > 0 {
			req.Header.Set("If-None-Match", string(tag))
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return
	}
	next, ok := parseDataset(raw)
	if !ok || staleDownload(next.Updated, dataJSON, path) {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), "prices-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	closeErr := f.Close()
	if err == nil && closeErr == nil && os.Rename(f.Name(), path) == nil {
		if tag := resp.Header.Get("ETag"); tag != "" {
			_ = os.WriteFile(path+".etag", []byte(tag), 0600)
		} else {
			_ = os.Remove(path + ".etag")
		}
	}
}

// parseDataset decodes and checks a dataset in one pass. The file is several
// megabytes, so decoding it more than once per run is most of a short report.
func parseDataset(raw []byte) (fileFormat, bool) {
	var f fileFormat
	if json.Unmarshal(raw, &f) != nil || !validFormat(f) {
		return fileFormat{}, false
	}
	return f, true
}

func validFormat(f fileFormat) bool {
	if f.Schema != SchemaVersion || f.Updated.IsZero() || len(f.Models) == 0 {
		return false
	}
	for _, models := range []map[string]*Model{f.Models, f.ByProvider} {
		for _, m := range models {
			if m == nil || len(m.Rates) == 0 {
				return false
			}
			for _, r := range m.Rates {
				if r.From.IsZero() {
					return false
				}
			}
			if hasNegativeRate(m) {
				return false
			}
		}
	}
	return true
}

func datasetUpdated(raw []byte) (Date, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return Date{}, false
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return Date{}, false
		}
		if key, _ := tok.(string); strings.EqualFold(key, "updated") {
			var d Date
			return d, dec.Decode(&d) == nil
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return Date{}, false
		}
	}
	return Date{}, false
}

func staleDownload(next Date, bundled []byte, path string) bool {
	bundledUpdated, _ := datasetUpdated(bundled)
	if next.Before(bundledUpdated) {
		return true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if d, ok := datasetUpdated(raw); !ok || !next.Before(d) {
		return false
	}
	f, ok := parseDataset(raw)
	return ok && !f.Updated.Before(bundledUpdated) && next.Before(f.Updated)
}

func hasNegativeRate(m *Model) bool {
	for i := range m.Rates {
		r := &m.Rates[i]
		if r.In < 0 || r.Out < 0 || r.CacheRead < 0 || r.CacheWrite < 0 || r.CacheWrite1h < 0 ||
			r.TierIn < 0 || r.TierOut < 0 || r.TierCacheRead < 0 || r.TierCacheWrite < 0 {
			return true
		}
		if o := r.OffPeak; o != nil {
			if o.In < 0 || o.Out < 0 || o.CacheRead < 0 || o.CacheWrite < 0 {
				return true
			}
		}
		if hasNegativeSpeedRate(r.Priority) || hasNegativeSpeedRate(r.Ultrafast) {
			return true
		}
	}
	return false
}

func hasNegativeSpeedRate(s *SpeedRate) bool {
	if s == nil {
		return false
	}
	return s.In < 0 || s.Out < 0 || s.CacheRead < 0 || s.CacheWrite < 0 ||
		s.TierIn < 0 || s.TierOut < 0 || s.TierCacheRead < 0 || s.TierCacheWrite < 0
}

// decode the bundled copy in full only when it is the one selected
func datasetAt(bundled []byte, path string) (fileFormat, error) {
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			if f, ok := parseDataset(raw); ok {
				if bundledUpdated, ok := datasetUpdated(bundled); ok && !f.Updated.Before(bundledUpdated) {
					return f, nil
				}
			}
		}
	}
	var f fileFormat
	if err := json.Unmarshal(bundled, &f); err != nil {
		return f, fmt.Errorf("embedded pricing data is corrupt: %w", err)
	}
	return f, nil
}
