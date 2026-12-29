package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/planstore"
)

const codexPlanFiles = 5

// Codex puts RateLimitSnapshot on event_msg/token_count and writes resets_at in Unix seconds
type codexRateWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      *int64  `json:"resets_at"`
}

type codexRateLimits struct {
	Primary   *codexRateWindow `json:"primary"`
	Secondary *codexRateWindow `json:"secondary"`
	PlanType  string           `json:"plan_type"`
}

type codexRateRecord struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type       string           `json:"type"`
		RateLimits *codexRateLimits `json:"rate_limits"`
	} `json:"payload"`
}

// CollectPlanWindows lets a summary keep the location of the latest
// reading while scanning for usage. Call it on a fresh set of scanners.
func CollectPlanWindows(scanners []Scanner) {
	for _, s := range scanners {
		if c, ok := s.(*Codex); ok {
			c.windows = &windowScan{}
		}
	}
}

type windowFile struct {
	path     string
	info     fs.FileInfo
	hint     limitCandidate
	seekable bool
}

type windowScan struct {
	files     []windowFile
	indexPath string
	index     limitIndex
}

func (s *windowScan) add(path string, d fs.DirEntry, packed bool) {
	info, err := d.Info()
	if err != nil {
		return
	}
	n := len(s.files)
	if n < codexPlanFiles {
		s.files = append(s.files, windowFile{})
	} else if !info.ModTime().After(s.files[n-1].info.ModTime()) {
		return
	}
	i := min(n, len(s.files)-1)
	for i > 0 && info.ModTime().After(s.files[i-1].info.ModTime()) {
		s.files[i] = s.files[i-1]
		i--
	}
	s.files[i] = windowFile{path: path, info: info, seekable: !packed && info.Mode().IsRegular()}
}

func (s *windowScan) track(path string) *limitCandidate {
	if s == nil {
		return nil
	}
	for i := range s.files {
		f := &s.files[i]
		if f.seekable && f.path == path {
			return &f.hint
		}
	}
	return nil
}

func (c *Codex) PlanWindows(ctx context.Context) ([]model.PlanWindow, error) {
	scan := c.windows
	if scan == nil || scan.files == nil {
		scan = new(windowScan)
		if err := c.walk(ctx, func(path string, d fs.DirEntry, _ string, packed bool) { scan.add(path, d, packed) }); err != nil {
			return nil, err
		}
	}
	files := scan.files
	if len(files) == 0 {
		return nil, nil
	}
	var next limitIndex
	var latest [codexPlanFiles]limitReading
	eachFile(ctx, len(files), func(i int) {
		latest[i], next[i] = files[i].read(ctx, &scan.index, scan.indexPath != "")
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scan.indexPath != "" && next != scan.index {
		next.save(scan.indexPath)
	}
	var best *codexRateLimits
	var observed time.Time
	for i := range files {
		r := latest[i]
		if r.limits != nil && (best == nil || r.at.After(observed)) {
			best, observed = r.limits, r.at
		}
	}
	if best == nil {
		return nil, nil
	}
	var out []model.PlanWindow
	for _, w := range []struct {
		name string
		win  *codexRateWindow
	}{{"primary", best.Primary}, {"secondary", best.Secondary}} {
		if w.win == nil {
			continue
		}
		pw := model.PlanWindow{
			Agent:       model.AgentCodex,
			Window:      cmp.Or(planWindowLabel(w.win.WindowMinutes), w.name),
			UsedPercent: w.win.UsedPercent,
			ObservedAt:  observed,
			Plan:        best.PlanType,
		}
		if w.win.ResetsAt != nil {
			pw.ResetsAt = planstore.ResetTime(*w.win.ResetsAt)
		}
		out = append(out, pw)
	}
	return out, nil
}

type limitReading struct {
	limits *codexRateLimits
	at     time.Time
}

func (file *windowFile) read(ctx context.Context, index *limitIndex, cache bool) (limitReading, limitEntry) {
	var best limitReading
	var entry limitEntry
	path, info := file.path, file.info
	f, err := os.Open(path)
	if err != nil {
		return best, entry
	}
	defer f.Close()
	track := file.seekable && sameLog(f, info)
	if track {
		if cache {
			entry.Key = limitKey(path, logStamp(info))
		}
		if file.hint.ready {
			hint := file.hint.entry
			hint.Key = entry.Key
			hint.CanExtend = true
			if got, ok := hint.read(f, info); ok {
				return got, hint
			}
		} else if old, ok := index.find(entry.Key); cache && ok {
			if got, ok := old.read(f, info); ok {
				return got, old
			}
		}
		adviseSequential(f, info)
	}
	text, closeLog, err := codexText(path, f)
	if err != nil {
		return best, limitEntry{}
	}
	defer closeLog()
	var pos lineCursor
	for line := range locatedLines(text, nil, &pos) {
		if ctx.Err() != nil {
			return limitReading{}, limitEntry{}
		}
		if hasRateLimits(line, false) {
			r := readLimits(line, info.ModTime())
			if r.limits != nil && (best.limits == nil || !r.at.Before(best.at)) {
				best = r
				entry.Span, entry.Check = pos.lineSpan, xxh3.Hash(line)
			}
		}
	}
	if track && cache && pos.done && sameLog(f, info) {
		return best, entry
	}
	return best, limitEntry{}
}

func readLimits(line []byte, mtime time.Time) limitReading {
	var r codexRateRecord
	if json.Unmarshal(line, &r) != nil || r.Type != "event_msg" || r.Payload.Type != "token_count" || r.Payload.RateLimits == nil {
		return limitReading{}
	}
	at, err := time.Parse(time.RFC3339, r.Timestamp)
	if err != nil {
		at = mtime
	}
	return limitReading{r.Payload.RateLimits, at}
}

// only an object can carry limits. A fragment of a skipped tool output
// can start inside the key, in which case a separate scan has to decide.
func hasRateLimits(line []byte, fragment bool) bool {
	for {
		i := bytes.IndexByte(line, '{')
		if i < 0 {
			return false
		}
		key := bytes.TrimRight(line[:i], " \t\r\n")
		if len(key) > 0 && key[len(key)-1] == ':' {
			key = bytes.TrimRight(key[:len(key)-1], " \t\r\n")
			if len(key) > 0 && key[len(key)-1] == '"' {
				key = key[:len(key)-1]
				k := bytes.LastIndexByte(key, '"')
				if k < 0 && fragment {
					return true
				}
				key = key[k+1:]
				if bytes.EqualFold(key, []byte("rate_limits")) || bytes.IndexByte(key, '\\') >= 0 {
					return true
				}
			}
		}
		if fragment && len(key) == 0 {
			return true
		}
		fragment = false
		line = line[i+1:]
	}
}
