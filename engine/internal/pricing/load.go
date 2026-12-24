package pricing

import (
	"embed"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// dataJSON is the offline fallback bundled with every binary.
//
//go:embed data/pricing.json
var dataJSON []byte

//go:embed codec.go date.go load.go refresh.go table.go
var sourceFiles embed.FS

const SchemaVersion = 2

type fileFormat struct {
	Schema     int                 `json:"schema"`
	Updated    Date                `json:"updated"`
	Sources    []string            `json:"sources,omitempty"`
	Models     map[string]*Model   `json:"models"`
	ByProvider map[string]*Model   `json:"by_provider,omitempty"`
	Aliases    map[string]string   `json:"aliases,omitempty"`
	Schedules  map[string]Schedule `json:"schedules,omitempty"`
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
	f, err := decodedDataset(dataJSON, cachePath())
	if err != nil {
		return nil, err
	}
	if f.Schema != SchemaVersion {
		return nil, fmt.Errorf("embedded pricing data is schema %d, this build expects %d", f.Schema, SchemaVersion)
	}
	tbl := &Table{
		Updated:    f.Updated,
		Models:     f.Models,
		ByProvider: f.ByProvider,
		Aliases:    f.Aliases,
		Schedules:  f.Schedules,
	}
	if tbl.Models == nil {
		tbl.Models = map[string]*Model{}
	}
	if tbl.ByProvider == nil {
		tbl.ByProvider = map[string]*Model{}
	}
	if tbl.Aliases == nil {
		tbl.Aliases = map[string]string{}
	}
	if tbl.Schedules == nil {
		tbl.Schedules = map[string]Schedule{}
	}
	for id, m := range tbl.Models {
		m.ID = id
		sortRates(m)
	}
	for _, m := range tbl.ByProvider {
		sortRates(m)
	}
	if err := applyOverride(tbl); err != nil {
		return nil, err
	}
	return tbl, nil
}

func decodedDataset(bundled []byte, path string) (fileFormat, error) {
	key, ok := datasetKey(bundled, path)
	if !ok {
		return datasetAt(bundled, path)
	}
	tablePath := strings.TrimSuffix(path, ".json") + ".table.bin"
	if f, ok := readDecoded(tablePath, key); ok {
		return f, nil
	}
	f, err := datasetAt(bundled, path)
	if err == nil {
		writeDecoded(tablePath, key, f)
	}
	return f, err
}

var (
	castagnoliTable = crc32.MakeTable(crc32.Castagnoli)
	sourceFilesCRC  = sync.OnceValue(func() uint32 {
		h := crc32.New(castagnoliTable)
		_ = fs.WalkDir(sourceFiles, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || strings.HasSuffix(name, "_test.go") {
				return err
			}
			raw, err := sourceFiles.ReadFile(name)
			h.Write([]byte(name + "\x00"))
			h.Write(raw)
			return err
		})
		return h.Sum32()
	})
	bundledDataCRC = sync.OnceValue(func() uint32 {
		return crc32.Checksum(dataJSON, castagnoliTable)
	})
)

func datasetKey(bundled []byte, path string) (string, bool) {
	if path == "" {
		return "", false
	}
	var bundleSum uint32
	if len(bundled) == len(dataJSON) && (len(bundled) == 0 || &bundled[0] == &dataJSON[0]) {
		bundleSum = bundledDataCRC()
	} else {
		bundleSum = crc32.Checksum(bundled, castagnoliTable)
	}
	key := fmt.Sprintf("%s:%08x:%d:%08x", runtime.Version(), sourceFilesCRC(), len(bundled), bundleSum)
	info, err := os.Stat(path)
	switch {
	case err == nil:
		key += fmt.Sprintf(":%d:%d", info.Size(), info.ModTime().UnixNano())
	case os.IsNotExist(err):
		key += ":none"
	default:
		return "", false
	}
	return key, true
}

const maxDecodedSize = 64 << 20

func readDecoded(path, key string) (fileFormat, bool) {
	f, err := os.Open(path)
	if err != nil {
		return fileFormat{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= 0 || info.Size() > maxDecodedSize {
		return fileFormat{}, false
	}
	raw := make([]byte, info.Size())
	if _, err := io.ReadFull(f, raw); err != nil {
		return fileFormat{}, false
	}
	dataset, ok := decodeDecodedRecord(raw, key)
	if !ok || !validFormat(dataset) {
		return fileFormat{}, false
	}
	return dataset, true
}

func writeDecoded(path, key string, data fileFormat) {
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".table-*.tmp")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	raw := encodeDecodedRecord(key, data)
	_, err = tmp.Write(raw)
	if closeErr := tmp.Close(); err == nil && closeErr == nil {
		_ = os.Rename(tmp.Name(), path)
	}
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
		if m == nil || len(m.Rates) == 0 || hasNegativeRate(m) {
			continue
		}
		m.ID = id
		sortRates(m)
		key := Normalize(id)
		tbl.Models[key] = m
		// lookup follows aliases first, so a bundled one would hide this price
		delete(tbl.Aliases, key)
		// drop bundled provider rates when overriding a model so provider-first lookup respects the override
		for pk := range tbl.ByProvider {
			if i := strings.Index(pk, providerSep); i >= 0 && pk[i+1:] == key {
				delete(tbl.ByProvider, pk)
			}
		}
	}
	for key, m := range f.ByProvider {
		if m == nil || len(m.Rates) == 0 || hasNegativeRate(m) {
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
}
