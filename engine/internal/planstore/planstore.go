// Package planstore keeps the subscription rate-limit windows a hook last
// received, for agents that do not write them to disk themselves: one JSON
// array of windows per agent under the user cache directory.
//
// It depends on nothing but model and the standard library, because
// dagda-statusline imports it and runs on every status line render.
package planstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ResetTime converts an agent's unix-second reset to a time, treating
// anything outside 2000 to 2100 as unknown: a millisecond value or garbage
// would otherwise become a year encoding/json refuses to marshal.
func ResetTime(seconds int64) time.Time {
	if seconds < 946684800 || seconds > 4102444800 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

// Expired reports whether a window's figure is stale: its reset has
// passed, or, when the agent gave no reset, the window's own length has gone
// by since it was seen.
func Expired(w model.PlanWindow, now time.Time) bool {
	if !w.ResetsAt.IsZero() {
		return !w.ResetsAt.After(now)
	}
	return !w.ObservedAt.Add(windowLength(w.Window)).After(now)
}

// Live drops expired windows.
func Live(windows []model.PlanWindow, now time.Time) []model.PlanWindow {
	var out []model.PlanWindow
	for _, w := range windows {
		if !Expired(w, now) {
			out = append(out, w)
		}
	}
	return out
}

// windowLength reads the length back out of a label like "5h" or "7d"; any
// other label gets the longest window sold, a week.
func windowLength(label string) time.Duration {
	n, err := strconv.Atoi(strings.TrimRight(label, "mhd"))
	if err != nil || n <= 0 || len(label) < 2 {
		return 7 * 24 * time.Hour
	}
	switch label[len(label)-1] {
	case 'm':
		return time.Duration(n) * time.Minute
	case 'h':
		return time.Duration(n) * time.Hour
	case 'd':
		return time.Duration(n) * 24 * time.Hour
	}
	return 7 * 24 * time.Hour
}

// DefaultDir is where snapshots live for this user.
func DefaultDir() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "dagda", "plan"), nil
}

// Path is the snapshot file for one agent.
func Path(dir string, agent model.Agent) string {
	return filepath.Join(dir, string(agent)+".json")
}

// Write replaces an agent's snapshot atomically.
func Write(dir string, agent model.Agent, windows []model.PlanWindow) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	removeStaleTemp(dir, agent)
	data, err := json.MarshalIndent(windows, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, string(agent)+".*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), Path(dir, agent)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// removeStaleTemp clears temp files a killed hook left behind. A minute is far
// longer than a write takes, so a live writer's file is never touched.
func removeStaleTemp(dir string, agent model.Agent) {
	matches, _ := filepath.Glob(filepath.Join(dir, string(agent)+".*.tmp"))
	for _, m := range matches {
		if info, err := os.Stat(m); err == nil && time.Since(info.ModTime()) > time.Minute {
			os.Remove(m)
		}
	}
}

// Read returns an agent's snapshot, or nil when none was recorded.
func Read(dir string, agent model.Agent) ([]model.PlanWindow, error) {
	data, err := os.ReadFile(Path(dir, agent))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var windows []model.PlanWindow
	if err := json.Unmarshal(data, &windows); err != nil {
		return nil, fmt.Errorf("%s: %w", Path(dir, agent), err)
	}
	return windows, nil
}
