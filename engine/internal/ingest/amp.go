package ingest

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gojson "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const ampAgent = model.Agent("amp")

type Amp struct {
	roots []string
}

func NewAmp() *Amp {
	var candidates []string
	if value := strings.TrimSpace(os.Getenv("AMP_DATA_DIR")); value != "" {
		for _, part := range strings.Split(value, ",") {
			candidates = append(candidates, strings.TrimSpace(part))
		}
	} else {
		data := os.Getenv("XDG_DATA_HOME")
		if !filepath.IsAbs(data) {
			if home := homeDir(); home != "" {
				data = filepath.Join(home, ".local", "share")
			}
		}
		if data != "" {
			candidates = append(candidates, filepath.Join(data, "amp"))
		}
	}
	return newAmpAt(candidates...)
}

func newAmpAt(dirs ...string) *Amp {
	a := &Amp{}
	seen := make(map[string]bool)
	for _, dir := range dirs {
		threads := existingDir(filepath.Join(dir, "threads"))
		if threads == "" || seen[threads] {
			continue
		}
		seen[threads] = true
		a.roots = append(a.roots, threads)
	}
	return a
}

func (a *Amp) Agent() model.Agent { return ampAgent }

func (a *Amp) Roots() []string { return a.roots }

type ampThread struct {
	ID       string    `json:"id"`
	Messages []ampSlot `json:"messages"`
	Ledger   *struct {
		Events []json.RawMessage `json:"events"`
	} `json:"usageLedger"`
}

// keep the index for replies without an id and discard tool output
type ampSlot struct{ reply *ampMessage }

func (s *ampSlot) UnmarshalJSON(b []byte) error {
	s.reply = nil
	if usageCandidate(b, 0) {
		var m ampMessage
		if gojson.Unmarshal(b, &m) == nil && m.Role == "assistant" && m.Usage != nil {
			s.reply = &m
		}
	}
	return nil
}

type ampMessage struct {
	Role      string          `json:"role"`
	MessageID json.RawMessage `json:"messageId"`
	Timestamp json.RawMessage `json:"timestamp"`
	Model     string          `json:"model"`
	Usage     *struct {
		Model       string          `json:"model"`
		Input       int64           `json:"inputTokens"`
		Output      int64           `json:"outputTokens"`
		CacheWrite  int64           `json:"cacheCreationInputTokens"`
		CacheRead   int64           `json:"cacheReadInputTokens"`
		TotalTokens int64           `json:"totalTokens"`
		Timestamp   json.RawMessage `json:"timestamp"`
		Credits     *float64        `json:"credits"`
	} `json:"usage"`
}

type ampLedgerEvent struct {
	ID          json.RawMessage `json:"id"`
	Timestamp   json.RawMessage `json:"timestamp"`
	Model       string          `json:"model"`
	ToMessageID json.RawMessage `json:"toMessageId"`
	Credits     *float64        `json:"credits"`
	Tokens      *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
		Total  int64 `json:"total"`
	} `json:"tokens"`
}

func (a *Amp) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, a, emit)
}

func (a *Amp) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	var paths []string
	var scanErr error
	for _, root := range a.roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				scanErr = errors.Join(scanErr, err)
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") {
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	logs, err := readLogs(ctx, paths, time.Time{}, logParser{name: "amp-thread-v1", parse: scanAmpThread})
	return logs, errors.Join(scanErr, err)
}

func scanAmpThread(path string, f io.Reader) ([]model.Record, string, error) {
	var thread ampThread
	if jsonv2.UnmarshalRead(f, &thread, recordOptions) != nil {
		return nil, "", nil
	}
	threadID := cmp.Or(thread.ID, strings.TrimSuffix(filepath.Base(path), ".json"))

	space := newTurnSpace()
	turns := space.free
	byMessage := make(map[string]int)
	for i, slot := range thread.Messages {
		if slot.reply == nil {
			continue
		}
		m := slot.reply
		u := m.Usage
		usage := model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
		bare := usage.IsZero()
		if bare {
			// a bare total cannot be split, so it is kept but left unpriced
			usage.Unclassified = u.TotalTokens
		}
		usage, ok := usage.Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		if !bare {
			usage.ContextTokens = usage.PromptTokens()
		}
		messageID := ampID(m.MessageID)
		key := identityKey("amp-message", threadID, cmp.Or(messageID, "index:"+strconv.Itoa(i)))
		turn := model.Turn{
			Key:       key,
			SessionID: threadID,
			Agent:     ampAgent,
			Timestamp: cmp.Or(ampTime(u.Timestamp), ampTime(m.Timestamp)),
			Model:     cmp.Or(u.Model, m.Model, "unknown"),
			Usage:     usage,
			Credits:   u.Credits,
		}
		if turn.Model == "unknown" {
			turn.UnpricedReason = "Amp message does not record the request model"
		}
		if messageID != "" {
			byMessage[messageID] = len(turns)
		}
		turns = model.AppendRecord(turns, turn)
	}

	if thread.Ledger == nil {
		return space.keep(turns), "", nil
	}
	for i, rawEvent := range thread.Ledger.Events {
		var e ampLedgerEvent
		if gojson.Unmarshal(rawEvent, &e) != nil {
			continue
		}
		if at, ok := byMessage[ampID(e.ToMessageID)]; ok {
			if turns[at].Credits == nil {
				updated := turns[at].Turn()
				updated.Credits = e.Credits
				turns[at].Set(&updated)
			}
			continue
		}
		if e.Tokens == nil {
			continue
		}
		usage := model.Usage{Input: e.Tokens.Input, Output: e.Tokens.Output}
		if usage.IsZero() {
			usage.Unclassified = e.Tokens.Total
		}
		usage, ok := usage.Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		turn := model.Turn{
			Key:       identityKey("amp-ledger", threadID, cmp.Or(ampID(e.ID), "index:"+strconv.Itoa(i))),
			SessionID: threadID,
			Agent:     ampAgent,
			Timestamp: ampTime(e.Timestamp),
			Model:     cmp.Or(e.Model, "unknown"),
			Usage:     usage,
			Credits:   e.Credits,
		}
		if turn.Model == "unknown" {
			turn.UnpricedReason = "Amp ledger event does not record the request model"
		}
		turns = model.AppendRecord(turns, turn)
	}
	return space.keep(turns), "", nil
}

func ampID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

func ampTime(raw json.RawMessage) time.Time {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return parseTime(s)
	}
	var ms int64
	if json.Unmarshal(raw, &ms) == nil && ms > 0 {
		return time.UnixMilli(ms).UTC()
	}
	return time.Time{}
}
