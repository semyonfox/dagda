package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/testhome"
)

// two people with the same usage and different names must get the same picture
func TestCardIsTheSameWhoeverMadeIt(t *testing.T) {
	draw := func(secret string) []byte {
		t.Helper()
		home := filepath.Join(t.TempDir(), secret)
		testhome.Set(t, home)
		for _, name := range []string{"CLAUDE_CONFIG_DIRS", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "T3CODE_HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "DAGDA_PRICING_FILE"} {
			t.Setenv(name, "")
		}
		t.Setenv("DAGDA_OFFLINE", "1")
		write := func(path string, lines ...string) {
			t.Helper()
			path = filepath.Join(home, path)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		call := func(id int, model string) string {
			return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-09-0%dT12:00:00Z","requestId":"r%d-%s","sessionId":"%s","cwd":"/home/%s","gitBranch":"%s","message":{"id":"m%d-%s","model":"%s","content":[{"type":"text","text":"%s"}],"usage":{"input_tokens":1000,"output_tokens":50}}}`,
				id, id, secret, secret, secret, secret, id, secret, model, secret)
		}
		write(".claude/projects/"+secret+"/"+secret+".jsonl",
			call(1, "claude-opus-5-5"), call(2, secret), call(3, secret+"-priced"), call(4, "claude-opus-5-5@"+secret))
		write(".dagda/pricing.json", `{"models":{"`+secret+`-priced":{"rates":[{"from":"2026-01-01","in":1,"out":1}]}}}`)
		output := filepath.Join(home, "card.png")
		code, stdout, stderr := runCapturedCLI(t, "card", "--since", "2026-09-01", "--until", "2026-09-05", "--project", secret, "-o", output)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Errorf("the output names %q: %s%s", secret, stdout, stderr)
		}
		png, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return png
	}
	if !bytes.Equal(draw("someone"), draw("example.org")) {
		t.Error("the picture depends on a name in the logs")
	}
}
