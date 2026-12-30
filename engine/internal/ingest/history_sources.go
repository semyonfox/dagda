package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/zeebo/xxh3"
)

func historyPath(dir string, agent model.Agent) string {
	return filepath.Join(dir, safeCacheName(string(agent))+historyScope(agent)+".dagda")
}

type folderSetting struct {
	name string
	dir  string // the folder used without it, under home. A tool can name that one too
}

// folderSettings point an agent at other logs, such as a second account's.
// Those keep their own history, or each folder would show the other's calls
var folderSettings = map[model.Agent][]folderSetting{
	model.AgentClaude:   {{"CLAUDE_CONFIG_DIRS", ".claude"}, {"CLAUDE_CONFIG_DIR", ".claude"}},
	model.AgentCodex:    {{"CODEX_HOME", ".codex"}},
	model.AgentCopilot:  {{"COPILOT_HOME", ".copilot"}, {copilotOTelFileExporterPathEnv, ""}},
	model.AgentCursor:   {{"DAGDA_CURSOR_DB", ""}},
	model.AgentGemini:   {{"GEMINI_CONFIG_DIR", ".gemini"}},
	model.AgentGrok:     {{"GROK_HOME", ".grok"}},
	model.AgentHermes:   {{"HERMES_HOME", ".hermes"}},
	model.AgentOpenCode: {{"OPENCODE_DATA_DIR", ".local/share/opencode"}, {"OPENCODE_DB", ""}, {"XDG_DATA_HOME", ".local/share"}},
	model.AgentPi:       {{"PI_CODING_AGENT_SESSION_DIR", ".pi/agent/sessions"}, {"PI_CODING_AGENT_DIR", ".pi/agent"}},
	model.AgentQwen:     {{"QWEN_DATA_DIR", ".qwen/projects"}, {"QWEN_HOME", ".qwen"}},
	ampAgent:            {{"AMP_DATA_DIR", ".local/share/amp"}, {"XDG_DATA_HOME", ".local/share"}},
	"cline-cli":         {{"CLINE_DATA_DIR", ".cline/data"}, {"CLINE_DIR", ".cline"}, {"CLINE_SESSION_DATA_DIR", ".cline/data/sessions"}},
	"codebuff":          {{"CODEBUFF_DATA_DIR", ".config/manicode"}},
	"codewhale":         {{"CODEWHALE_HOME", ".codewhale"}},
	"droid":             {{"FACTORY_DIR", ".factory"}},
	"dsh":               {{"DSH_HOME", ".dsh"}},
	"forge":             {{"FORGE_CONFIG", ".forge"}},
	"gajae-code":        {{"GJC_CODING_AGENT_DIR", ".gjc/agent"}, {"XDG_DATA_HOME", ".local/share"}},
	"goose":             {{"GOOSE_PATH_ROOT", ""}, {"XDG_DATA_HOME", ".local/share"}},
	"kilo-code":         {{"KILO_DB", ""}, {"XDG_DATA_HOME", ".local/share"}},
	"kimi":              {{"KIMI_SHARE_DIR", ".kimi"}},
	"kimicode":          {{"KIMI_CODE_HOME", ".kimi-code"}},
	"lingtai-tui":       {{"LINGTAI_HOME", ".lingtai"}, {"LINGTAI_TUI_HOME", ".lingtai"}},
	"mimo-code":         {{"XDG_DATA_HOME", ".local/share"}},
	"mistral-vibe":      {{"VIBE_HOME", ".vibe"}},
	"muse":              {{"XDG_DATA_HOME", ".local/share"}},
	"mux":               {{"XUM_ROOT", ".xum"}, {"MUX_ROOT", ".mux"}},
	"omp":               {{"PI_CODING_AGENT_DIR", ".omp/agent"}, {"XDG_DATA_HOME", ".local/share"}},
	"openclaude":        {{"OPENCLAUDE_CONFIG_DIR", ".openclaude"}},
	"openclaw":          {{"OPENCLAW_STATE_DIR", ".openclaw"}},
	"qoder":             {{"QODER_CONFIG_DIR", ".qoder"}, {"QODERCN_CONFIG_DIR", ".qoder-cn"}},
	"quickdesk":         {{"QUICKWORK_HOME", ".quickwork"}},
	"raven":             {{"RAVEN_HOME", ".raven"}},
	"reasonix":          {{"REASONIX_STATE_HOME", ".reasonix"}, {"REASONIX_HOME", ".reasonix"}},
	"sable":             {{"SABLE_HOME", ".sable"}},
	"senpi":             {{"SENPI_CODING_AGENT_DIR", ".senpi/agent"}},
	"warp":              {{"WARP_DB_PATH", ""}},
	"zed":               {{"XDG_DATA_HOME", ".local/share"}},
	"zerostack":         {{"ZS_DATA_DIR", ".local/share/zerostack"}, {"XDG_DATA_HOME", ".local/share"}},
}

func historyScope(agent model.Agent) string {
	scope, home := "", homeDir()
	for _, setting := range folderSettings[agent] {
		v := strings.TrimSpace(os.Getenv(setting.name))
		if v == "" {
			continue
		}
		v = filepath.Clean(expandHome(v, home))
		if setting.dir == "" || v != filepath.Join(home, setting.dir) {
			scope += setting.name + "=" + v + "\n"
		}
	}
	if scope == "" {
		return ""
	}
	return fmt.Sprintf("-%016x", xxh3.HashString(scope))
}

func nativeHistory(s Scanner) bool {
	switch scannerCacheMode(s) {
	case "native", "native-sqlite", "native-sdk-sqlite":
		return s.Agent() != "vercel-gateway"
	}
	return false
}

// Sources includes a local agent that no longer has any files. An
// explicit replacement such as a Cursor CSV remains a separate source
func Sources(disabled bool, agents ...string) (string, []Scanner, error) {
	switch strings.ToLower(os.Getenv("DAGDA_HISTORY")) {
	case "off", "0", "false", "no":
		disabled = true
	}
	if disabled {
		return "", Available(agents...), nil
	}
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home := homeDir()
		if home == "" {
			return "", Available(agents...), nil
		}
		state = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(state, "dagda", "history")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	for _, f := range files {
		// a run that was stopped partway leaves its unfinished file
		if strings.HasPrefix(f.Name(), ".history-") {
			if info, err := f.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				os.Remove(filepath.Join(dir, f.Name()))
			}
		}
	}
	var scanners []Scanner
	for _, s := range All(agents...) {
		if !Selected(s, agents) {
			continue
		}
		if len(s.Roots()) > 0 {
			scanners = append(scanners, s)
			continue
		}
		if len(files) > 0 {
			name := filepath.Base(historyPath(dir, s.Agent()))
			if slices.ContainsFunc(files, func(f os.DirEntry) bool { return f.Name() == name }) {
				scanners = append(scanners, historyOnly{s.Agent()})
			}
		}
	}
	return dir, scanners, err
}

type historyOnly struct{ agent model.Agent }

func (s historyOnly) Agent() model.Agent { return s.agent }

func (s historyOnly) Roots() []string { return nil }

func (s historyOnly) Scan(context.Context, func(model.Turn)) error { return nil }

func (r *Result) RetainedRecords() int {
	n := 0
	for _, t := range r.Turns {
		if t.Retained {
			n++
		}
	}
	return n
}
