package ingest

import (
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func isolateProviderDiscovery(t *testing.T) {
	t.Helper()
	// Discovery must not inspect the developer's agent directories.
	for _, name := range []string{
		"AMP_DATA_DIR", "CLAUDE_CONFIG_DIR", "CLAUDE_CONFIG_DIRS", "CLINE_DATA_DIR", "CLINE_DIR", "CLINE_SESSION_DATA_DIR", "CODEBUFF_DATA_DIR", "CODEWHALE_HOME", "CODEX_HOME", "COPILOT_HOME", "COPILOT_OTEL_FILE_EXPORTER_PATH", "DSH_HOME", "FACTORY_DIR", "FORGE_CONFIG", "GJC_CODING_AGENT_DIR", "GEMINI_CONFIG_DIR", "GOOSE_PATH_ROOT", "GROK_HOME", "HERMES_HOME", "KILO_DB", "KIMI_CODE_HOME", "KIMI_SHARE_DIR", "LINGTAI_HOME", "LINGTAI_TUI_HOME", "OPENCLAUDE_CONFIG_DIR", "OPENCLAW_STATE_DIR", "OPENCODE_DATA_DIR", "OPENCODE_DB", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "T3CODE_HOME", "QUICKWORK_HOME", "QODERCN_CONFIG_DIR", "QODER_CONFIG_DIR", "QWEN_DATA_DIR", "QWEN_HOME", "REASONIX_HOME", "REASONIX_STATE_HOME", "RAVEN_HOME", "SABLE_HOME", "SENPI_CODING_AGENT_DIR", "DAGDA_ANTIGRAVITY_DIR", "DAGDA_CURSOR_AGENT_DIR", "DAGDA_CURSOR_CSV", "DAGDA_CURSOR_DB", "DAGDA_VERCEL_REPORT", "VIBE_HOME", "WARP_DB_PATH", "ZS_DATA_DIR",
	} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
}

func TestCatalogSeparatesScannersFromSourceLimits(t *testing.T) {
	isolateProviderDiscovery(t)
	seen := map[string]bool{}
	for _, s := range All() {
		id := string(s.Agent())
		if seen[id] || SourceLimitation(id) != "" {
			t.Fatalf("duplicate or source-limited scanner %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 56 {
		t.Fatalf("registered %d scanners, want 56", len(seen))
	}
	rows := Catalog()
	if len(rows) != 58 {
		t.Fatalf("catalog has %d entries, want 58", len(rows))
	}
	for _, row := range rows {
		if row.Status == "source-limited" && (seen[row.Agent] || row.Coverage == "") {
			t.Fatalf("invalid limitation: %+v", row)
		}
		if row.ExplicitOnly && row.Agent != "cursor-agent" && row.Agent != "vercel-gateway" {
			t.Fatalf("unexpected opt-in scanner: %+v", row)
		}
	}
}

func TestProviderRegistryMatchesScannersAndSourceLimits(t *testing.T) {
	isolateProviderDiscovery(t)
	var scanners, sourceLimited int
	for _, provider := range providers {
		if provider.agent == "" || !KnownAgent(strings.ToUpper(string(provider.agent))) {
			t.Fatalf("invalid provider id %q", provider.agent)
		}
		if provider.newScanner == nil {
			sourceLimited++
			if provider.status != providerSourceLimited || provider.coverage == "" {
				t.Fatalf("invalid source-limited adapter: %+v", provider)
			}
			continue
		}
		scanners++
		if scanner := provider.newScanner(new(discovery)); scanner.Agent() != provider.agent {
			t.Fatalf("constructor agent %q does not match registry id %q", scanner.Agent(), provider.agent)
		}
	}
	if scanners != 56 || sourceLimited != 2 {
		t.Fatalf("registry has %d scanners and %d source-limited adapters, want 56 and 2", scanners, sourceLimited)
	}

	wantOrder := []string{"claude", "codex", "hermes", "opencode", "gemini", "pi", "cline", "cline-cli", "copilot", "kilo-code", "roo-code", "mux", "zerostack", "quickdesk", "antigravity", "vercel-gateway", "cursor-agent", "qwen", "kimi", "kimicode", "mistral-vibe", "zcode", "forge", "goose", "zed", "openclaude", "openclaw", "omp", "droid", "ibm-bob", "kiro", "cursor", "grok", "codewhale", "codebuff", "devin", "open-design", "lingtai-tui", "warp", "dsh", "amp", "command-code", "codebuddy", "workbuddy", "reasonix", "junie", "mimo-code", "senpi", "gajae-code", "zoo-code", "muse", "qoder", "free-pi", "kimchi", "sable", "raven"}
	got := All()
	if len(got) != len(wantOrder) {
		t.Fatalf("scanner order has %d entries, want %d", len(got), len(wantOrder))
	}
	for i, scanner := range got {
		if string(scanner.Agent()) != wantOrder[i] {
			t.Fatalf("scanner %d = %q, want %q", i, scanner.Agent(), wantOrder[i])
		}
	}
}

func TestKnownAgentDoesNotConstructScanners(t *testing.T) {
	called := false
	providers = append(providers, providerEntry{
		agent: "test-no-probe",
		newScanner: func(*discovery) Scanner {
			called = true
			return nil
		},
		status: providerLocal,
	})
	t.Cleanup(func() { providers = providers[:len(providers)-1] })

	if !KnownAgent("TEST-NO-PROBE") || KnownAgent("missing-agent") {
		t.Fatal("known-agent lookup returned the wrong result")
	}
	if called {
		t.Fatal("known-agent lookup constructed a scanner")
	}
}

func TestScannerSelectionPreservesCaseInsensitiveAgentFilters(t *testing.T) {
	if !Selected(&Claude{}, []string{"CLAUDE"}) || Selected(&Codex{}, []string{"CLAUDE"}) {
		t.Fatal("scanner filtering disagrees with report agent filtering")
	}
	if Selected(&VercelGateway{}, nil) || !Selected(&VercelGateway{}, []string{"VERCEL-GATEWAY"}) {
		t.Fatal("explicit importer selection ignored")
	}
	if SourceLimitation("GROKBOT") == "" {
		t.Fatal("source limitation bypassed by case")
	}
}
