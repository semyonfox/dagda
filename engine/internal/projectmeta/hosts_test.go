package projectmeta

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func writeHostDB(t *testing.T, dbPath string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestLoadProjectLineageReadsOtherAgentHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("T3CODE_HOME", filepath.Join(home, "no-t3"))
	t.Setenv("SUPERSET_HOME_DIR", "")
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	repo := func(name string) string { return filepath.Join(home, "code", name) }
	tree := func(parts ...string) string { return filepath.Join(append([]string{home, "trees"}, parts...)...) }

	// paradev keeps archived workspaces; a deleted project is not evidence
	writeHostDB(t, filepath.Join(home, ".paradev", "host", "org-1", "host.db"),
		`CREATE TABLE projects (id TEXT PRIMARY KEY, repo_path TEXT NOT NULL, deleted_at INTEGER)`,
		`CREATE TABLE workspaces (id TEXT PRIMARY KEY, project_id TEXT, worktree_path TEXT NOT NULL, type TEXT NOT NULL, archived_at INTEGER)`,
		`INSERT INTO projects VALUES ('p1', '`+repo("alpha")+`', NULL), ('p2', '`+repo("gone")+`', 1)`,
		`INSERT INTO workspaces VALUES
			('w1', 'p1', '`+tree("paradev", "archived")+`', 'worktree', 1700000000000),
			('w2', 'p1', '`+repo("alpha")+`', 'local', NULL),
			('w3', 'p2', '`+tree("paradev", "of-deleted")+`', 'worktree', NULL),
			('w4', 'p1', '`+tree("contested")+`', 'worktree', NULL)`,
	)
	// emdash links a worktree row to its repository row; remote rows live elsewhere
	writeHostDB(t, filepath.Join(config, "emdash", "emdash4.db"),
		`CREATE TABLE workspaces (id TEXT PRIMARY KEY, kind TEXT, location TEXT, parent_id TEXT, path TEXT, untracked_at TEXT)`,
		`INSERT INTO workspaces VALUES
			('r1', 'repository', 'local', NULL, '`+repo("beta")+`', NULL),
			('t1', 'worktree', 'local', 'r1', '`+tree("emdash", "untracked")+`', '2026-11-01'),
			('t2', 'worktree', 'remote', 'r1', '`+tree("emdash", "remote")+`', NULL),
			('t3', 'worktree', 'local', 'r1', '`+tree("contested")+`', NULL)`,
	)
	// vibe kanban: one single-repo workspace and one with two repos
	writeHostDB(t, filepath.Join(vibeKanbanDataDir(home), "db.v2.sqlite"),
		`CREATE TABLE repos (id BLOB PRIMARY KEY, path TEXT NOT NULL, name TEXT NOT NULL)`,
		`CREATE TABLE workspaces (id BLOB PRIMARY KEY, container_ref TEXT, worktree_deleted INTEGER)`,
		`CREATE TABLE workspace_repos (id BLOB PRIMARY KEY, workspace_id BLOB, repo_id BLOB)`,
		`INSERT INTO repos VALUES (x'01', '`+repo("gamma")+`', 'gamma'), (x'02', '`+repo("delta")+`', 'delta')`,
		`INSERT INTO workspaces VALUES (x'a1', '`+tree("vk", "solo")+`', 1), (x'a2', '`+tree("vk", "pair")+`', 0)`,
		`INSERT INTO workspace_repos VALUES (x'b1', x'a1', x'01'), (x'b2', x'a2', x'01'), (x'b3', x'a2', x'02')`,
	)
	// claude squad keeps a paused instance whose worktree is gone
	stateDir := filepath.Join(home, ".claude-squad")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := `{"help_screens_seen":1,"instances":[{"title":"paused","worktree":{"repo_path":"` +
		filepath.ToSlash(repo("epsilon")) + `","worktree_path":"` + filepath.ToSlash(tree("squad", "paused")) + `"}}]}`
	if err := os.WriteFile(filepath.Join(stateDir, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	lineage, err := LoadProjectLineage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		tree("paradev", "archived"): repo("alpha"),
		tree("emdash", "untracked"): repo("beta"),
		tree("vk", "solo", "gamma"): repo("gamma"),
		tree("vk", "solo"):          repo("gamma"),
		tree("vk", "pair", "gamma"): repo("gamma"),
		tree("vk", "pair", "delta"): repo("delta"),
		tree("squad", "paused"):     repo("epsilon"),
	}
	if len(lineage.WorktreeRoots) != len(want) {
		t.Fatalf("worktree roots = %v, want %v", lineage.WorktreeRoots, want)
	}
	for worktree, root := range want {
		if got := lineage.WorktreeRoots[worktree]; got != root {
			t.Fatalf("%s maps to %q, want %q (all: %v)", worktree, got, root, lineage.WorktreeRoots)
		}
	}
}

func TestLoadProjectLineageSkipsUnknownHostLayouts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("T3CODE_HOME", filepath.Join(home, "no-t3"))
	t.Setenv("SUPERSET_HOME_DIR", filepath.Join(home, "paradev"))
	// a host database from a release with other tables is no evidence and no warning
	writeHostDB(t, filepath.Join(home, "paradev", "host", "org", "host.db"), `CREATE TABLE other (id TEXT)`)
	lineage, err := LoadProjectLineage(context.Background())
	if err != nil || len(lineage.WorktreeRoots) != 0 {
		t.Fatalf("lineage = %v, err = %v", lineage.WorktreeRoots, err)
	}
}
