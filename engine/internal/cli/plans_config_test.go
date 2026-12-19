package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBrokenSubscriptionStopsTheReport(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA", "T3CODE_HOME"} {
		t.Setenv(name, root)
	}
	t.Setenv("DAGDA_OFFLINE", "1")
	t.Setenv("DAGDA_PRICING_FILE", filepath.Join(root, "missing-pricing.json"))
	path := filepath.Join(root, "plans.json")
	if err := os.WriteFile(path, []byte(`{"subscriptions":[{"agent":"claude","name":"Pro","monthly_usd":20,"from":"2026-02-31"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAGDA_PLANS_FILE", path)
	code, stdout, stderr := runCapturedCLI(t, "summary", "--json")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "2026-02-31") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if err := os.WriteFile(path, []byte(`{"subscriptions":[{"agent":"claudee","name":"Pro","monthly_usd":20}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCapturedCLI(t, "summary", "--json")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "unknown agent") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
