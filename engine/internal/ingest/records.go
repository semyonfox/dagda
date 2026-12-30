package ingest

import (
	"bufio"
	"compress/gzip"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	fastgzip "github.com/klauspost/compress/gzip"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ADR-0003
const (
	recordsFormat  = "dagda-records"
	recordsVersion = 2
)

type recordsHeader struct {
	Format  string
	Version int
	// Readers fingerprints the parser code. Identities only match when both
	// machines derive them the same way.
	Readers string
}

const localKeyPrefix = "local:"

func localKey(kind string, parts ...string) string {
	return identityKey(localKeyPrefix+kind, parts...)
}

// portablePath names a store the same way on every machine it is copied to,
// as its place under the home dir in the spelling the disk uses.
func portablePath(path string) string {
	path, home := diskSpelling(filepath.Clean(path)), homeDir()
	if home != "" {
		if rel, err := filepath.Rel(diskSpelling(home), path); err == nil && !filepath.IsAbs(rel) &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}

// diskSpelling gives each part of path the case its directory entry has, so
// two spellings of one store agree and two stores never do. macOS and Windows
// can both host case-sensitive directories, so the platform can't decide.
func diskSpelling(path string) string {
	dir, name := filepath.Dir(path), filepath.Base(path)
	if dir == path {
		return strings.ToLower(path) // a drive letter or share has no case
	}
	entries, _ := os.ReadDir(dir) // an unlisted part keeps the case it was given
	folded := ""
	for _, e := range entries {
		if e.Name() == name {
			folded = ""
			break
		}
		if strings.EqualFold(e.Name(), name) {
			folded = e.Name()
		}
	}
	if folded != "" && sameFile(filepath.Join(dir, folded), path) {
		name = folded
	}
	return filepath.Join(diskSpelling(dir), name)
}

func sameFile(a, b string) bool {
	x, errX := os.Stat(a)
	y, errY := os.Stat(b)
	return errX == nil && errY == nil && os.SameFile(x, y)
}

func WriteRecords(w io.Writer, turns []*model.Record) error {
	// keep the export readable by versions that use a flat Turn
	out := make([]model.Turn, len(turns))
	for i, t := range turns {
		out[i] = t.Turn()
		if strings.HasPrefix(t.Key, localKeyPrefix) {
			out[i].Key = ""
		}
		if t.Endpoint != "" {
			// only the origin can leave the machine
			out[i].Endpoint, _ = endpointOrigin(t.Endpoint)
		}
	}
	// gob buffers the entire slice. Reclaim the scan before that second
	// large allocation, unless the caller chose their own GC settings
	if len(out) >= 32<<10 && os.Getenv("GOGC") == "" && os.Getenv("GOMEMLIMIT") == "" {
		runtime.GC()
	}
	zw, err := fastgzip.NewWriterLevel(w, fastgzip.BestSpeed)
	if err != nil {
		return err
	}
	enc := gob.NewEncoder(zw)
	if err := enc.Encode(recordsHeader{Format: recordsFormat, Version: recordsVersion, Readers: parserVersion()}); err != nil {
		return err
	}
	if err := enc.Encode(out); err != nil {
		return err
	}
	return zw.Close()
}

func ReadRecords(r io.Reader) (turns []model.Turn, sameReaders bool, err error) {
	zr, err := gzip.NewReader(bufio.NewReader(r))
	if err != nil {
		return nil, false, errors.New("not a dagda export (written by dagda export)")
	}
	payload := bufio.NewReader(zr)
	dec := gob.NewDecoder(payload)
	var header recordsHeader
	if err := dec.Decode(&header); err != nil || header.Format != recordsFormat {
		return nil, false, errors.New("not a dagda export (written by dagda export)")
	}
	if header.Version != recordsVersion {
		return nil, false, fmt.Errorf("export version %d is not supported; export again with this dagda version", header.Version)
	}
	if err := dec.Decode(&turns); err != nil {
		return nil, false, fmt.Errorf("damaged export: %w", err)
	}
	// gob may finish before gzip checks the trailer. use the same buffer for both reads
	if _, err := payload.ReadByte(); err != io.EOF {
		if err == nil {
			err = errors.New("unexpected data after records")
		}
		return nil, false, fmt.Errorf("damaged export: %w", err)
	}
	for i := range turns {
		t := &turns[i]
		if t.Agent == "" {
			return nil, false, fmt.Errorf("record %d has no agent", i+1)
		}
		usage, ok := t.Usage.SanitizeAggregate()
		if !ok {
			return nil, false, fmt.Errorf("record %d has implausible token counts", i+1)
		}
		t.Usage, t.Copies = usage, 0
		if c := t.Coverage; c != nil && c.Shutdown != nil {
			total, ok := c.Shutdown.SanitizeAggregate()
			if !ok || total != *c.Shutdown || t.Agent != model.AgentCopilot || !t.Aggregate || total.Total() < usage.Total() {
				return nil, false, fmt.Errorf("record %d has invalid shutdown totals", i+1)
			}
		}
		if strings.HasPrefix(t.Key, localKeyPrefix) {
			t.Key = ""
		}
		if t.Endpoint != "" {
			t.Endpoint, _ = endpointOrigin(t.Endpoint)
		}
	}
	return turns, header.Readers == parserVersion(), nil
}
