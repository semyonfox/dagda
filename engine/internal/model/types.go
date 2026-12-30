// ADR-0002
package model

import (
	"math"
	"time"
)

type Agent string

const (
	AgentClaude      Agent = "claude"
	AgentCodex       Agent = "codex"
	AgentOpenCode    Agent = "opencode"
	AgentHermes      Agent = "hermes"
	AgentGemini      Agent = "gemini"
	AgentAntigravity Agent = "antigravity"
	AgentCopilot     Agent = "copilot"
	AgentCursor      Agent = "cursor"
	AgentQwen        Agent = "qwen"
	AgentGrok        Agent = "grok"
	AgentCline       Agent = "cline"
	AgentPi          Agent = "pi"
)

// ProjectSession identifies one provider conversation without conflating
// identical session IDs from different agents.
type ProjectSession struct {
	Agent     Agent
	SessionID string
}

type ProjectLineage struct {
	SessionRoots  map[ProjectSession]string
	WorktreeRoots map[string]string
	// MovedRoots maps a project's earlier workspace root to its current one,
	// for repos the host recorded as moved or renamed.
	MovedRoots map[string]string
	// SessionTitles are the names a host such as T3 Code gave its threads
	SessionTitles map[ProjectSession]string
}

type Usage struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cache_read"`
	CacheWrite    int64 `json:"cache_write"`
	CacheWrite1h  int64 `json:"cache_write_1h,omitempty"`
	Reasoning     int64 `json:"reasoning,omitempty"`
	ContextTokens int64 `json:"context_tokens,omitempty"`
	// Unclassified is measured usage whose input/output/cache split is absent.
	// It contributes to token totals but cannot be assigned a token price.
	Unclassified int64 `json:"unclassified,omitempty"`
}

func (u Usage) Total() int64 {
	n := AddTokens(u.Input, u.Output)
	n = AddTokens(n, u.CacheRead)
	n = AddTokens(n, u.CacheWrite)
	return AddTokens(n, u.Unclassified)
}

// PromptTokens is the prompt size the long-context tier reads. A corrupt
// negative bucket counts as zero, so it can't pull the prompt under the tier.
func (u Usage) PromptTokens() int64 {
	return AddTokens(AddTokens(max(u.Input, 0), max(u.CacheRead, 0)), max(u.CacheWrite, 0))
}

// AddTokens saturates so a wrapped token total cannot look like a small bill.
func AddTokens(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func (u *Usage) Add(o Usage) {
	u.Input = AddTokens(u.Input, o.Input)
	u.Output = AddTokens(u.Output, o.Output)
	u.CacheRead = AddTokens(u.CacheRead, o.CacheRead)
	u.CacheWrite = AddTokens(u.CacheWrite, o.CacheWrite)
	u.CacheWrite1h = AddTokens(u.CacheWrite1h, o.CacheWrite1h)
	u.Reasoning = AddTokens(u.Reasoning, o.Reasoning)
	u.Unclassified = AddTokens(u.Unclassified, o.Unclassified)
	if o.ContextTokens > u.ContextTokens {
		u.ContextTokens = o.ContextTokens
	}
}

func (u Usage) IsZero() bool { return u.Total() == 0 && u.Reasoning == 0 }

// the limit is a corruption check for individual API calls, so session aggregates bypass it
const MaxPerCallTokens = 50_000_000

func (u Usage) Sanitize() (Usage, bool) {
	return u.sanitize(MaxPerCallTokens)
}

// SanitizeAggregate allows long-lived session counters beyond one prompt's
// bound, while keeping enough integer headroom to sum the disjoint buckets.
func (u Usage) SanitizeAggregate() (Usage, bool) {
	return u.sanitize(math.MaxInt64 / 16)
}

func (u Usage) sanitize(limit int64) (Usage, bool) {
	clamp := func(v *int64) {
		if *v < 0 {
			*v = 0
		}
	}
	clamp(&u.Input)
	clamp(&u.Output)
	clamp(&u.CacheRead)
	clamp(&u.CacheWrite)
	clamp(&u.CacheWrite1h)
	clamp(&u.Reasoning)
	clamp(&u.ContextTokens)
	clamp(&u.Unclassified)

	for _, v := range [...]int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.Reasoning, u.Unclassified} {
		if v > limit {
			return u, false
		}
	}
	// The 1-hour cache figure is a subset of the cache writes, never an extra
	// bucket, so a larger value is a misread rather than extra spend.
	if u.CacheWrite1h > u.CacheWrite {
		u.CacheWrite1h = u.CacheWrite
	}
	return u, true
}

type Turn struct {
	Key       string `json:"key"`
	SessionID string `json:"session_id"`
	Agent     Agent  `json:"agent"`

	Timestamp time.Time `json:"timestamp"`

	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`

	Endpoint string `json:"endpoint,omitempty"`

	Project string `json:"project,omitempty"`
	// use a verified tool worktree only when the recorded session directory has no repo
	CommandDir string `json:"command_dir,omitempty"`
	// ProjectRemote is the project's normalised origin URL, set by an export
	// so another machine can match its own clone
	ProjectRemote string `json:"project_remote,omitempty"`
	// Branch is the git branch the agent recorded for the call
	Branch string `json:"branch,omitempty"`
	Usage  Usage  `json:"usage"`

	RuntimeAgent     Agent  `json:"runtime_agent,omitempty"`
	RuntimeSessionID string `json:"runtime_session_id,omitempty"`
	// ExcludedReason retains overlapping usage for audit without adding
	// it to totals when its native executor history is also available.
	ExcludedReason string `json:"excluded_reason,omitempty"`

	ServiceTier string `json:"service_tier,omitempty"`
	// InferenceGeo is the region the call was pinned to, which can cost extra
	InferenceGeo string `json:"inference_geo,omitempty"`

	Subagent bool `json:"subagent,omitempty"`

	// Aggregate marks usage that cannot be resolved into individual calls.
	// Its timestamp is an attribution estimate and its context size is unknown.
	Aggregate bool `json:"aggregate,omitempty"`
	// UnpricedReason preserves the recorded model while excluding usage whose
	// accounting fields or model attribution are insufficient for pricing.
	UnpricedReason string `json:"unpriced_reason,omitempty"`
	// Credits are provider-reported metering units, not dollars or tokens.
	// Different agents' credits are never combined or assigned an exchange rate.
	Credits *float64 `json:"credits,omitempty"`
	// ReplayHeuristic marks legacy Codex history processed using timing.
	ReplayHeuristic bool      `json:"replay_heuristic,omitempty"`
	Coverage        *Coverage `json:"coverage,omitempty"`

	// Copies counts the repeats folded into this call while it was being read.
	// The scan moves them into its duplicate count.
	Copies int64 `json:"-"`
}

// Coverage preserves the evidence needed to recognise a second representation
// when a parent session disappears, or an export predates a new ledger
type Coverage struct {
	CounterDelay time.Duration
	Copy         bool
	Included     []string
	Shutdown     *Usage
}

// Record stores a turn in memory. Neighbours in the same log usually
// share all the session attributes, even when they use different models.
type Record struct {
	*Attributes
	Key        string
	Timestamp  time.Time
	Model      string
	CommandDir string
	Usage      Usage
	Copies     int64
	Coverage   *Coverage
}

// Attributes are shared and immutable. Use Set to change just one record.
type Attributes struct {
	SessionID        string
	Agent            Agent
	Provider         string
	Endpoint         string
	Project          string
	ProjectRemote    string
	Branch           string
	RuntimeAgent     Agent
	RuntimeSessionID string
	ExcludedReason   string
	ServiceTier      string
	InferenceGeo     string
	Subagent         bool
	Aggregate        bool
	UnpricedReason   string
	Credits          *float64
	ReplayHeuristic  bool
	// retained is local report provenance. An export is fresh evidence at its destination
	Retained bool
}

func (r *Record) Set(t *Turn) {
	d := Attributes{
		SessionID:        t.SessionID,
		Agent:            t.Agent,
		Provider:         t.Provider,
		Endpoint:         t.Endpoint,
		Project:          t.Project,
		ProjectRemote:    t.ProjectRemote,
		Branch:           t.Branch,
		RuntimeAgent:     t.RuntimeAgent,
		RuntimeSessionID: t.RuntimeSessionID,
		ExcludedReason:   t.ExcludedReason,
		ServiceTier:      t.ServiceTier,
		InferenceGeo:     t.InferenceGeo,
		Subagent:         t.Subagent,
		Aggregate:        t.Aggregate,
		UnpricedReason:   t.UnpricedReason,
		Credits:          t.Credits,
		ReplayHeuristic:  t.ReplayHeuristic,
		Retained:         r.Attributes != nil && r.Retained,
	}
	if r.Attributes == nil || *r.Attributes != d {
		r.Attributes = new(d)
	}
	r.Key, r.Model, r.CommandDir = t.Key, t.Model, t.CommandDir
	r.Timestamp, r.Usage, r.Copies, r.Coverage = t.Timestamp, t.Usage, t.Copies, t.Coverage
}

func AppendRecord(records []Record, t Turn) []Record {
	n := len(records)
	if n < cap(records) {
		records = records[:n+1]
	} else {
		records = append(records, Record{})
	}
	r := &records[n]
	if n > 0 {
		r.Attributes = records[n-1].Attributes
	}
	r.Set(&t)
	return records
}

// Turn restores the flat form used by scanners and exports.
func (r *Record) Turn() Turn {
	return Turn{
		Key:              r.Key,
		SessionID:        r.SessionID,
		Agent:            r.Agent,
		Timestamp:        r.Timestamp,
		Model:            r.Model,
		Provider:         r.Provider,
		Endpoint:         r.Endpoint,
		Project:          r.Project,
		CommandDir:       r.CommandDir,
		ProjectRemote:    r.ProjectRemote,
		Branch:           r.Branch,
		Usage:            r.Usage,
		RuntimeAgent:     r.RuntimeAgent,
		RuntimeSessionID: r.RuntimeSessionID,
		ExcludedReason:   r.ExcludedReason,
		ServiceTier:      r.ServiceTier,
		InferenceGeo:     r.InferenceGeo,
		Subagent:         r.Subagent,
		Aggregate:        r.Aggregate,
		UnpricedReason:   r.UnpricedReason,
		Credits:          r.Credits,
		ReplayHeuristic:  r.ReplayHeuristic,
		Copies:           r.Copies,
		Coverage:         r.Coverage,
	}
}

type PlanWindow struct {
	Agent       Agent   `json:"agent"`
	Window      string  `json:"window"`
	UsedPercent float64 `json:"used_percent"`
	// ResetsAt is zero, and omitted from JSON, when the agent did not say.
	ResetsAt   time.Time `json:"resets_at,omitzero"`
	ObservedAt time.Time `json:"observed_at"`
	Plan       string    `json:"plan,omitempty"`
}
