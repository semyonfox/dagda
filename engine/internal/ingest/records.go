package ingest

import (
	"bufio"
	"compress/gzip"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"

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

func portablePath(path string) string {
	path = filepath.Clean(path)
	home := homeDir()
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		path, home = strings.ToLower(path), strings.ToLower(home)
	}
	if home != "" {
		if rel, err := filepath.Rel(home, path); err == nil && !filepath.IsAbs(rel) &&
			rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(path)
}

func WriteRecords(w io.Writer, turns []model.Turn) error {
	out := make([]model.Turn, len(turns))
	for i, t := range turns {
		if strings.HasPrefix(t.Key, localKeyPrefix) {
			t.Key = ""
		}
		if t.Endpoint != "" {
			// an endpoint that can't be reduced to its origin may carry a
			// credential, so it stays on this machine
			t.Endpoint, _ = endpointOrigin(t.Endpoint)
		}
		out[i] = t
	}
	zw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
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
	dec := gob.NewDecoder(zr)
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
	for i := range turns {
		t := &turns[i]
		if t.Agent == "" {
			return nil, false, fmt.Errorf("record %d has no agent", i+1)
		}
		usage, ok := t.Usage.SanitizeAggregate()
		if !ok {
			return nil, false, fmt.Errorf("record %d has implausible token counts", i+1)
		}
		t.Usage = usage
		if strings.HasPrefix(t.Key, localKeyPrefix) {
			t.Key = ""
		}
		if t.Endpoint != "" {
			t.Endpoint, _ = endpointOrigin(t.Endpoint)
		}
	}
	return turns, header.Readers == parserVersion(), nil
}
