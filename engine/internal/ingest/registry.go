package ingest

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type ProviderInfo struct {
	Agent        string   `json:"agent"`
	Installed    bool     `json:"installed"`
	Roots        []string `json:"roots,omitempty"`
	Status       string   `json:"status"`
	Coverage     string   `json:"coverage,omitempty"`
	ExplicitOnly bool     `json:"explicit_only,omitempty"`
}

type providerStatus string

const (
	providerLocal         providerStatus = "local"
	providerImport        providerStatus = "import"
	providerCredits       providerStatus = "credits"
	providerSourceLimited providerStatus = "source-limited"
)

// share directory listings and editor settings for one scan only
type discovery struct {
	editorDirs, homeEntries []string
	t3                      map[string][]string
}

type providerEntry struct {
	agent      model.Agent
	newScanner func(*discovery) Scanner
	coverage   string
	status     providerStatus
	statusFor  func(Scanner) providerStatus
}

func scannerProvider[T Scanner](agent model.Agent, newScanner func() T, coverage string, status providerStatus) providerEntry {
	return sharedProvider(agent, func(*discovery) T { return newScanner() }, coverage, status)
}

func sharedProvider[T Scanner](agent model.Agent, makeScanner func(*discovery) T, coverage string, status providerStatus) providerEntry {
	return providerEntry{
		agent:      agent,
		newScanner: func(d *discovery) Scanner { return makeScanner(d) },
		coverage:   coverage,
		status:     status,
	}
}

func sourceLimitedProvider(agent model.Agent, coverage string) providerEntry {
	return providerEntry{agent: agent, coverage: coverage, status: providerSourceLimited}
}

func importedAntigravity(Scanner) providerStatus {
	if os.Getenv("DAGDA_ANTIGRAVITY_DIR") != "" {
		return providerImport
	}
	return providerLocal
}

func importedCursor(scanner Scanner) providerStatus {
	if cursor, ok := scanner.(*Cursor); ok && cursor.path != "" {
		return providerImport
	}
	return providerLocal
}

func importedCursorAgent(scanner Scanner) providerStatus {
	if cursor, ok := scanner.(*CursorAgent); ok && cursor.root != "" {
		return providerImport
	}
	return providerLocal
}

// scanners run in precedence order because the first one owns duplicate attribution
var providers = []providerEntry{
	sharedProvider(model.AgentClaude, (*discovery).claude, "", providerLocal),
	sharedProvider(model.AgentCodex, (*discovery).codex, "", providerLocal),
	scannerProvider(model.AgentHermes, NewHermes, "", providerLocal),
	sharedProvider(model.AgentOpenCode, (*discovery).openCode, "", providerLocal),
	scannerProvider(model.AgentGemini, NewGemini, "", providerLocal),
	sharedProvider(model.AgentPi, (*discovery).pi, "", providerLocal),
	sharedProvider(model.AgentCline, (*discovery).cline, "Legacy IDE task requests; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("cline-cli"), NewClineCLI, "Native v1 session messages and aggregate fallback", providerLocal),
	sharedProvider(model.AgentCopilot, (*discovery).copilot, "Native CLI accounting and measured VS Code chat totals; optional OTel file fallback", providerLocal),
	scannerProvider(model.Agent("kilo-code"), NewKilo, "", providerLocal),
	sharedProvider(model.Agent("roo-code"), (*discovery).rooCode, "Legacy IDE task requests; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("mux"), NewMux, "Assistant step aggregates and separately billed tool models", providerLocal),
	scannerProvider(model.Agent("zerostack"), NewZerostack, "Session totals using final protocol; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("quickdesk"), NewQuickdesk, "Legacy local EMF metrics; unpriced; no current cloud history", providerLocal),
	{agent: model.AgentAntigravity, newScanner: func(*discovery) Scanner { return NewAntigravity() }, coverage: "Native CLI/IDE and T3 Code profile SQLite invocation counters; optional DAGDA_ANTIGRAVITY_DIR stream-json replacement", status: providerLocal, statusFor: importedAntigravity},
	scannerProvider(model.Agent("vercel-gateway"), NewVercelGateway, "DAGDA_VERCEL_REPORT: single report snapshot; unpriced; may overlap native logs", providerImport),
	{agent: model.Agent("cursor-agent"), newScanner: func(*discovery) Scanner { return NewCursorAgent() }, coverage: "Local SDK runs (T3 Code and other SDK hosts) priced at the run model; optional DAGDA_CURSOR_AGENT_DIR saved results; CLI and ACP transcripts carry no usage", status: providerLocal, statusFor: importedCursorAgent},
	scannerProvider(model.AgentQwen, NewQwen, "", providerLocal),
	scannerProvider(model.Agent("kimi"), NewKimi, "", providerLocal),
	scannerProvider(model.Agent("kimicode"), NewKimiCode, "", providerLocal),
	scannerProvider(model.Agent("mistral-vibe"), NewVibe, "Session totals; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("zcode"), NewZCode, "Observed local model_usage SQLite schema", providerLocal),
	scannerProvider(model.Agent("forge"), NewForge, "Actual persisted usage only; conversation timestamp is approximate", providerLocal),
	scannerProvider(model.Agent("goose"), NewGoose, "Session totals; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("zed"), NewZed, "Request/session aggregates; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("openclaude"), NewOpenClaude, "", providerLocal),
	scannerProvider(model.Agent("openclaw"), NewOpenClaw, "Active SQLite transcripts and JSONL; compressed cold archives excluded", providerLocal),
	scannerProvider(model.Agent("omp"), NewOMP, "", providerLocal),
	scannerProvider(model.Agent("droid"), NewDroid, "Session totals; historical model attribution unavailable", providerLocal),
	scannerProvider(model.Agent("ibm-bob"), NewIBMBob, "Observed IDE task metrics; unpriced", providerLocal),
	scannerProvider(model.Agent("kiro"), NewKiro, "CLI credits only; no tokens, USD conversion, or IDE history", providerCredits),
	{agent: model.AgentCursor, newScanner: func(*discovery) Scanner { return NewCursor() }, coverage: "Automatic IDE SQLite discovery; best-effort counters, gaps disclosed; DAGDA_CURSOR_CSV replaces local history", status: providerLocal, statusFor: importedCursor},
	scannerProvider(model.AgentGrok, NewGrok, "", providerLocal),
	scannerProvider(model.Agent("codewhale"), NewCodeWhale, "Measured session total only; unclassified and unpriced", providerLocal),
	scannerProvider(model.Agent("codebuff"), NewCodebuff, "Native generation usage or credits; cumulative runState history excluded", providerLocal),
	scannerProvider(model.Agent("devin"), NewDevin, "Local CLI ATIF step metrics; no cloud account usage", providerLocal),
	scannerProvider(model.Agent("open-design"), NewOpenDesign, "", providerLocal),
	scannerProvider(model.Agent("lingtai-tui"), NewLingTai, "", providerLocal),
	scannerProvider(model.Agent("warp"), NewWarp, "Measured conversation/model total only; unclassified and unpriced", providerLocal),
	scannerProvider(model.Agent("dsh"), NewDSH, "", providerLocal),
	scannerProvider(ampAgent, NewAmp, "Thread message usage and unmatched ledger events; credits kept separate", providerLocal),
	scannerProvider(model.Agent("command-code"), NewCommandCode, "Version 3 transcripts; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("codebuddy"), NewCodeBuddy, "CLI transcripts, not IDE extension logs; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("workbuddy"), NewWorkBuddy, "Project transcripts; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("reasonix"), NewReasonix, "Daily statistics, which name no session or project; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("junie"), NewJunie, "CLI session events; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("mimo-code"), NewMiMoCode, "Sessions it imported are left to their own agent; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("senpi"), NewSenpi, "Sessions and OmO task children; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("gajae-code"), NewGajaeCode, "Checked against fixtures only", providerLocal),
	sharedProvider(model.Agent("zoo-code"), (*discovery).zooCode, "IDE task requests; historical model attribution unavailable; checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("muse"), NewMuse, "Muse Code model and review completions including child logs, checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("qoder"), NewQoder, "Qoder and Qoder CN CLI requests with exposed token counters, checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("free-pi"), NewFreePi, "Checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("kimchi"), NewKimchi, "Pi sessions and side chats, checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("sable"), NewSable, "Version 1 model responses, checked against fixtures only", providerLocal),
	scannerProvider(model.Agent("raven"), NewRaven, "Version 2 usage telemetry, checked against fixtures only", providerLocal),
	sourceLimitedProvider(model.Agent("crush"), "Stored counters describe the latest context, not cumulative usage; no measured history reader"),
	sourceLimitedProvider(model.Agent("grokbot"), "Local transcript mirror has no measured usage; no token estimates imported"),
}

// filter before constructing readers, as discovery itself can walk several directories
func All(agents ...string) []Scanner {
	var d discovery
	scanners := make([]Scanner, 0, len(providers))
	for _, provider := range providers {
		if provider.newScanner != nil && (len(agents) == 0 || matches(provider.agent, agents)) {
			scanners = append(scanners, provider.newScanner(&d))
		}
	}
	return scanners
}

type UsualPath struct{ Agent, Path string }

// UsualPaths lists the best known agents' log folders for this user, whether
// or not they exist, so an empty result can say where it looked.
func UsualPaths() []UsualPath {
	var out []UsualPath
	for _, p := range []struct{ agent, env, def, logs string }{
		{"claude", "CLAUDE_CONFIG_DIR", ".claude", "projects"},
		{"codex", "CODEX_HOME", ".codex", "sessions"},
		{"copilot", "COPILOT_HOME", ".copilot", "session-state"},
		{"cursor-agent", "", ".cursor", "projects"},
		{"gemini", "GEMINI_CONFIG_DIR", ".gemini", "tmp"},
		{"opencode", "", filepath.Join(".local", "share"), "opencode"},
	} {
		dir := filepath.Join(homeDir(), p.def)
		if p.env != "" && os.Getenv(p.env) != "" {
			dir = os.Getenv(p.env)
		}
		out = append(out, UsualPath{p.agent, filepath.Join(dir, p.logs)})
	}
	return out
}

func Available(agents ...string) []Scanner {
	var out []Scanner
	for _, scanner := range All(agents...) {
		if Selected(scanner, agents) && len(scanner.Roots()) > 0 {
			out = append(out, scanner)
		}
	}
	return out
}

// Selected prevents an agent filter from reading every other provider's store.
// Overlapping gateway snapshots require explicit selection even when configured.
func Selected(scanner Scanner, agents []string) bool {
	if len(agents) == 0 {
		if explicit, ok := scanner.(interface{ ExplicitOnly() bool }); ok && explicit.ExplicitOnly() {
			return false
		}
		return true
	}
	return matches(scanner.Agent(), agents)
}

func matches(id model.Agent, agents []string) bool {
	for _, agent := range agents {
		if strings.EqualFold(string(id), agent) {
			return true
		}
	}
	return false
}

func KnownAgent(id string) bool {
	_, ok := CatalogName(id)
	return ok
}

// CatalogName is an agent's identifier as the catalogue spells it
func CatalogName(id string) (string, bool) {
	for _, provider := range providers {
		if strings.EqualFold(string(provider.agent), id) {
			return string(provider.agent), true
		}
	}
	return "", false
}

func Catalog() []ProviderInfo {
	var d discovery
	rows := make([]ProviderInfo, 0, len(providers))
	for _, provider := range providers {
		row := ProviderInfo{Agent: string(provider.agent), Status: string(provider.status), Coverage: provider.coverage}
		if provider.newScanner != nil {
			scanner := provider.newScanner(&d)
			roots := scanner.Roots()
			row.Installed = len(roots) > 0
			row.Roots = roots
			if provider.statusFor != nil {
				row.Status = string(provider.statusFor(scanner))
			}
			if explicit, ok := scanner.(interface{ ExplicitOnly() bool }); ok {
				row.ExplicitOnly = explicit.ExplicitOnly()
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Agent < rows[j].Agent })
	return rows
}

func SourceLimitation(id string) string {
	for _, provider := range providers {
		if provider.status == providerSourceLimited && strings.EqualFold(string(provider.agent), id) {
			return provider.coverage
		}
	}
	return ""
}
