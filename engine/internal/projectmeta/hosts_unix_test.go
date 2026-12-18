//go:build unix

package projectmeta

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func TestUnreadableHostMetadataIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file mode")
	}
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("T3CODE_HOME", filepath.Join(home, "no-t3"))
	t.Setenv("SUPERSET_HOME_DIR", "")

	host := filepath.Join(home, ".paradev", "host")
	if err := os.MkdirAll(host, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(host, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(host, 0o700) })

	_, err := LoadProjectLineage(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Paradev") {
		t.Fatalf("err = %v, want an unreadable Paradev directory", err)
	}
}
