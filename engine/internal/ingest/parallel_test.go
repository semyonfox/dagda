package ingest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnreadableFileIsReportedAndOthersAreKept(t *testing.T) {
	root := t.TempDir()
	bad, good := filepath.Join(root, "projects", "p", "bad.jsonl"), filepath.Join(root, "projects", "p", "good.jsonl")
	writeFile(t, bad, claudeLine("m1", "r1", "m", "2026-08-01T10:00:00Z", 10, 1, 0, 0))
	writeFile(t, good, claudeLine("m2", "r2", "m", "2026-08-01T10:00:00Z", 20, 2, 0, 0))
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(bad); err == nil {
		f.Close()
		t.Skip("this user can read a mode 0 file")
	}
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 1 || res.Turns[0].Usage.Input != 20 {
		t.Fatalf("turns = %+v, want only the readable file's", res.Turns)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), bad) {
		t.Fatalf("errors = %v, want one naming %s", res.Errors, bad)
	}
}
