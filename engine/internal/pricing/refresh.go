package pricing

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gojson "github.com/goccy/go-json"
	"github.com/zeebo/xxh3"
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
const maxDownload = 16 << 20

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
	// throttle failed checks too. A 304 or failed request leaves the previous layout intact
	if now := time.Now(); os.Chtimes(path+".checked", now, now) != nil {
		_ = os.WriteFile(path+".checked", nil, 0600)
	}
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
	raw, err := readPrices(io.LimitReader(resp.Body, maxDownload), dataJSON, resp.ContentLength)
	if err != nil {
		return
	}
	// an identical download has already been checked when the binary was built
	var updated Date
	var stamp []byte
	if raw == dataJSON {
		var ok bool
		if updated, ok = datasetUpdated(dataJSON); !ok {
			return
		}
	} else {
		next, mark, ok := downloadedPrices([]byte(raw))
		if !ok {
			return
		}
		updated, stamp = next.Updated, mark
	}
	if staleDownload(updated, dataJSON, path) {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), "prices-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(raw)
	closeErr := f.Close()
	if err == nil && closeErr == nil && os.Rename(f.Name(), path) == nil {
		_ = os.WriteFile(path+".checked", stamp, 0600)
		_ = os.Remove(strings.TrimSuffix(path, ".json") + ".table.bin") // older versions kept a decoded copy
		if tag := resp.Header.Get("ETag"); tag != "" {
			_ = os.WriteFile(path+".etag", []byte(tag), 0600)
		} else {
			_ = os.Remove(path + ".etag")
		}
	}
}

// compare the encoder output in chunks to avoid another copy of the whole file
type priceMatch []byte

func (m *priceMatch) Write(chunk []byte) (int, error) {
	if !bytes.HasPrefix(*m, chunk) {
		return 0, errDataset
	}
	*m = (*m)[len(chunk):]
	return len(chunk), nil
}

func (f *fileFormat) matches(data []byte) bool {
	if len(f.ByProvider) == 0 || len(f.Aliases) == 0 {
		return false
	}
	// firstMember distinguishes the first two tables by the provider separator
	for id := range f.Models {
		if strings.Contains(id, providerSep) || strings.Contains(id, writtenSep) {
			return false
		}
	}
	for key := range f.ByProvider {
		if strings.Count(key, providerSep) != 1 || strings.Contains(key, writtenSep) {
			return false
		}
	}
	rest := priceMatch(data)
	enc := jsontext.NewEncoder(&rest, json.DefaultOptionsV1(), jsontext.WithIndent("  "))
	return jsonv2.MarshalEncode(enc, f) == nil && len(rest) == 0
}

// use binary search only when the parsed prices reproduce the entire
// download. A different layout or an unknown field takes the usual decoder.
func downloadedPrices(raw []byte) (fileFormat, []byte, bool) {
	var f fileFormat
	if gojson.UnmarshalWithOption(raw, &f, gojson.DecodeNoCopyString()) == nil && validFormat(f) && f.matches(raw) {
		stamp := xxh3.Hash128(raw).Bytes()
		return f, stamp[:], true
	}
	checked, ok := parseDataset(raw)
	return checked, nil, ok
}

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
			if !validModel(m) || slices.ContainsFunc(m.Rates, func(r Rate) bool { return r.From.IsZero() }) {
				return false
			}
		}
	}
	return true
}

func validModel(m *Model) bool {
	return m != nil && len(m.Rates) > 0 && !hasNegativeRate(m)
}

func datasetUpdated(raw string) (Date, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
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

func staleDownload(next Date, bundled, path string) bool {
	bundledUpdated, _ := datasetUpdated(bundled)
	if next.Before(bundledUpdated) {
		return true
	}
	raw, _, err := readText(path, bundled)
	if err != nil {
		return false
	}
	if d, ok := datasetUpdated(raw); !ok || !next.Before(d) {
		return false
	}
	f, ok := parseDataset([]byte(raw))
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
