package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const (
	scanCacheVersion = 7
	maxScanCacheSize = 256 << 20
)

type scanCacheRecord struct {
	Version     int            `json:"version"`
	Namespace   string         `json:"namespace"`
	Fingerprint string         `json:"fingerprint"`
	Turns       []model.Record `json:"turns"`
}

type fileCacheContextKey struct{}

// scannerCacheInputs is intentionally private. Production scanners are
// whitelisted below; synthetic scanners use it to exercise cache invariants.
type scannerCacheInputs interface {
	cacheInputs() []string
}

var errNestedCacheSymlink = errors.New("nested source symlink")

func cacheInputsForScanner(scanner Scanner) ([]string, bool) {
	if source, ok := scanner.(scannerCacheInputs); ok {
		return source.cacheInputs(), true
	}
	inputs := append([]string(nil), scanner.Roots()...)
	switch scanner.(type) {
	case *Antigravity, *Cursor, *CursorAgent:
		return inputs, true
	case *OpenCode, *Kilo, *MiMoCode, *Zed, *Goose, *Forge, *ZCode, *Warp:
		// overrides can name a database without a recognised extension
		for _, path := range inputs {
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, false
			}
			if !sqliteLike(real) {
				inputs = append(inputs, real+"-wal", real+"-journal")
			}
		}
		return inputs, true
	case *Hermes:
		for _, db := range inputs {
			inputs = append(inputs, filepath.Join(filepath.Dir(db), "logs"))
		}
		return inputs, true
	default:
		return nil, false
	}
}

func sameCacheInputs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	for i := range a {
		a[i], b[i] = filepath.Clean(a[i]), filepath.Clean(b[i])
	}
	sort.Strings(a)
	sort.Strings(b)
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func cacheNamespace(scanner Scanner) string {
	h := sha256.New()
	io.WriteString(h, "dagda-scan-cache-v1\n")
	io.WriteString(h, runtime.Version()+"\n")
	io.WriteString(h, fmt.Sprintf("%T\n", scanner))
	io.WriteString(h, string(scanner.Agent())+"\n")
	io.WriteString(h, "mode:"+scannerCacheMode(scanner)+"\n")
	io.WriteString(h, "parser:"+parserVersion()+"\n")
	zone, offset := time.Now().Zone()
	fmt.Fprintf(h, "tz:%s:%s:%s:%d\n", os.Getenv("TZ"), time.Local.String(), zone, offset)
	return hex.EncodeToString(h.Sum(nil))
}

func scannerCachePath(cacheDir, kind string, scanner Scanner, inputs []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%T\n%s\n%s\n", scanner, scanner.Agent(), scannerCacheMode(scanner))
	for _, input := range inputs {
		io.WriteString(h, filepath.Clean(input)+"\n")
	}
	name := safeCacheName(string(scanner.Agent()))
	return filepath.Join(cacheDir, kind, name+"-"+hex.EncodeToString(h.Sum(nil)[:12])+".gob")
}

// dropOldCaches removes what versions before the log cache kept for a scanner:
// a file for every log, and a second copy of all its calls.
func dropOldCaches(cacheDir string, scanner Scanner, roots []string) {
	_ = os.RemoveAll(filepath.Join(cacheDir, "files"))
	old := scannerCachePath(cacheDir, "providers", scanner, roots)
	_ = os.Remove(old)
	_ = os.Remove(strings.TrimSuffix(old, ".gob") + ".json")
}

func scannerCacheMode(scanner Scanner) string {
	switch s := scanner.(type) {
	case *Antigravity:
		if s.streamRoot != "" {
			return "saved-stream"
		}
		return "native-sqlite"
	case *Cursor:
		if s.dbPath != "" {
			return "native-sqlite"
		}
		return "csv-import"
	case *CursorAgent:
		if s.root != "" {
			return "saved-sdk-results"
		}
		return "native-sdk-sqlite"
	default:
		return "native"
	}
}

func safeCacheName(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "provider"
	}
	return b.String()
}

func sourceFingerprint(inputs []string) (string, bool, error) {
	inputs = append([]string(nil), inputs...)
	sort.Strings(inputs)
	h := sha256.New()
	for _, input := range inputs {
		if err := fingerprintPath(h, filepath.Clean(input), filepath.Clean(input), true); err != nil {
			if errors.Is(err, errNestedCacheSymlink) {
				return "", false, nil
			}
			return "", false, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), true, nil
}

func fingerprintPath(h io.Writer, logical, physical string, root bool) error {
	info, err := os.Lstat(physical)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(h, "missing\x00%s\n", logical)
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(physical)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "link\x00%s\x00%s\x00%d\x00%d\x00%o\n", logical, target, info.Size(), info.ModTime().UnixNano(), info.Mode())
		if !root {
			// a link can stay unchanged while its target changes
			return errNestedCacheSymlink
		}
		resolved, err := filepath.EvalSymlinks(physical)
		if err != nil {
			return err
		}
		return fingerprintPath(h, logical+"->"+resolved, resolved, true)
	}
	if info.IsDir() {
		// ignore directory timestamps so SQLite shared-memory churn does not invalidate the cache
		fmt.Fprintf(h, "dir\x00%s\x00%o\n", logical, info.Mode())
	} else {
		fmt.Fprintf(h, "node\x00%s\x00%d\x00%d\x00%o\n", logical, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	if !info.IsDir() {
		if root && info.Mode().IsRegular() && sqliteLike(physical) {
			for _, suffix := range []string{"-wal", "-journal"} {
				if err := fingerprintPath(h, logical+suffix, physical+suffix, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	entries, err := os.ReadDir(physical)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "-shm") {
			continue
		}
		if err := fingerprintPath(h, filepath.Join(logical, entry.Name()), filepath.Join(physical, entry.Name()), false); err != nil {
			return err
		}
	}
	return nil
}

func sqliteLike(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".sqlite") || strings.HasSuffix(name, ".vscdb")
}

func loadScanCache(path, namespace, fingerprint string) ([]model.Record, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maxScanCacheSize {
		return nil, false
	}
	raw := make([]byte, info.Size())
	if _, err := io.ReadFull(f, raw); err != nil {
		return nil, false
	}
	record, err := decodeCacheRecord(raw)
	if err != nil || record.Version != scanCacheVersion || record.Namespace != namespace || record.Fingerprint != fingerprint {
		return nil, false
	}
	return record.Turns, true
}

func (b *scanBatch) writeScanCache(path, namespace, fingerprint string) error {
	raw, calls, err := encodeCacheRecord(namespace, fingerprint, b.logs...)
	b.raw = calls
	if err != nil {
		return err
	}
	if len(raw) > maxScanCacheSize {
		return errors.New("scan cache record exceeds size bound")
	}
	if err := replaceCacheFile(path, func(f *os.File) error { _, err := f.Write(raw); return err }); err != nil {
		return err
	}
	// version 1 wrote the same record as JSON beside this file
	_ = os.Remove(strings.TrimSuffix(path, ".gob") + ".json")
	return nil
}

func sanitizeCachedTurns(turns []model.Record) ([]model.Record, bool) {
	out := turns
	var prev, origin string
	for i := range out {
		if out[i].Endpoint == "" {
			continue
		}
		if out[i].Endpoint != prev {
			var ok bool
			origin, ok = endpointOrigin(out[i].Endpoint)
			if !ok {
				return nil, false
			}
			// keep the caller's original endpoints if a later one is invalid
			if prev == "" {
				out = slices.Clone(turns)
			}
			prev = out[i].Endpoint
		}
		updated := out[i].Turn()
		updated.Endpoint = origin
		out[i].Set(&updated)
	}
	return out, true
}

// saved calls outlive their log, so an endpoint we can't keep costs only itself
func withoutBadEndpoints(turns []model.Record) []model.Record {
	if safe, ok := sanitizeCachedTurns(turns); ok {
		return safe
	}
	out := slices.Clone(turns)
	for i := range out {
		if out[i].Endpoint != "" {
			t := out[i].Turn()
			t.Endpoint, _ = endpointOrigin(t.Endpoint)
			out[i].Set(&t)
		}
	}
	return out
}

// endpointOrigin keeps only an endpoint's scheme and host, which is all billing
// classification reads. Paths, queries and credentials never leave the parser.
func endpointOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return (&url.URL{Scheme: scheme, Host: strings.ToLower(u.Host)}).String(), true
}

func withFileCache(ctx context.Context, cache *logCache) context.Context {
	return context.WithValue(ctx, fileCacheContextKey{}, cache)
}
