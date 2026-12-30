package pricing

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zeebo/xxh3"
)

// dataJSON is the offline fallback bundled with every binary.
//
//go:embed data/pricing.json
var dataJSON string

const SchemaVersion = 2

type fileFormat struct {
	Schedules  map[string]Schedule `json:"schedules,omitempty"`
	Schema     int                 `json:"schema"`
	Updated    Date                `json:"updated"`
	Sources    []string            `json:"sources,omitempty"`
	Models     map[string]*Model   `json:"models"`
	ByProvider map[string]*Model   `json:"by_provider,omitempty"`
	Aliases    map[string]string   `json:"aliases,omitempty"`
}

var (
	once    sync.Once
	loaded  *Table
	loadErr error
)

// Load checks for updated prices every few hours, then loads the cached or bundled
// dataset and applies the user's overrides once per process.
func Load() (*Table, error) {
	once.Do(func() {
		Refresh()
		loaded, loadErr = load()
	})
	return loaded, loadErr
}

func load() (*Table, error) {
	data, err := currentDataset(dataJSON, cachePath())
	if err != nil {
		return nil, err
	}
	tbl := data.table()
	if err := applyOverride(tbl); err != nil {
		return nil, err
	}
	return tbl, nil
}

// currentDataset is the downloaded copy, or the bundled one when that's newer
// or the download is unusable. Refresh checked every rate before saving it.
func currentDataset(bundled, path string) (*dataset, error) {
	if path != "" {
		if raw, ordered, err := readText(path, bundled); err == nil {
			if d, err := indexLayout(raw, ordered || raw == dataJSON); err == nil {
				if updated, ok := datasetUpdated(bundled); ok && !d.updated.Before(updated) {
					return d, nil
				}
			}
		}
	}
	d, err := indexDataset(bundled)
	if err != nil {
		return nil, fmt.Errorf("embedded pricing data is corrupt: %w", err)
	}
	return d, nil
}

// a matching .checked file means this download used pricing-sync's layout.
// compare the contents even when a replacement has the same date and size.
func readText(path, bundled string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	var size int64
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	var stamp [16]byte
	marker, err := os.Open(path + ".checked")
	if err == nil {
		_, err = io.ReadFull(marker, stamp[:])
		_ = marker.Close()
	}
	if err != nil {
		raw, err := readPrices(f, bundled, size)
		return raw, false, err
	}
	digest := xxh3.New128()
	raw, err := readPrices(io.TeeReader(f, digest), bundled, size)
	return raw, bytes.Equal(stamp[:], digest.Sum(nil)), err
}

// compare as we read. The downloaded prices often match the bundled
// file, in which case we only need room for the current chunk
func readPrices(r io.Reader, bundled string, size int64) (string, error) {
	buf := make([]byte, 64<<10)
	var b strings.Builder
	for at := 0; ; {
		n, err := r.Read(buf)
		if err != nil && err != io.EOF {
			return "", err
		}
		if n > len(bundled)-at || string(buf[:n]) != bundled[at:at+n] {
			if size < 0 {
				size = int64(len(bundled) + len(bundled)/8)
			}
			b.Grow(int(min(size, maxDownload)))
			b.WriteString(bundled[:at])
			b.Write(buf[:n])
			if err == io.EOF {
				return b.String(), nil
			}
			break
		}
		at += n
		if err == io.EOF {
			return bundled[:at], nil
		}
	}
	_, err := io.CopyBuffer(&b, r, buf)
	return b.String(), err
}

func applyOverride(tbl *Table) error {
	path := os.Getenv("DAGDA_PRICING_FILE")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		path = filepath.Join(home, ".dagda", "pricing.json")
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var f fileFormat
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for id, m := range f.Models {
		if !validModel(m) {
			continue
		}
		m.ID = id
		sortRates(m)
		tbl.Models[Normalize(id)] = m
	}
	for key, m := range f.ByProvider {
		if !validModel(m) {
			continue
		}
		sortRates(m)
		tbl.ByProvider[key] = m
	}
	for from, to := range f.Aliases {
		tbl.Aliases[Normalize(from)] = Normalize(to)
	}
	return nil
}

func sortRates(m *Model) {
	// Insertion sort: rate series are tiny (a handful of entries) and usually
	// already ordered, so this beats pulling in sort machinery per model.
	for i := 1; i < len(m.Rates); i++ {
		for j := i; j > 0 && m.Rates[j].From.Before(m.Rates[j-1].From); j-- {
			m.Rates[j], m.Rates[j-1] = m.Rates[j-1], m.Rates[j]
		}
	}
	m.setEffectiveTimes()
}
