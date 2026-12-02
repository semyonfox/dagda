package projectmeta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// LoadProjectLineage returns verified project relationships from every agent
// host dagda knows. T3 Code gives the richest record. Paradev, Emdash, Vibe
// Kanban and Claude Squad each keep worktree records that outlive the
// worktree, which is what groups a deleted or paused worktree's usage under
// its repo. A worktree two hosts place in different repos is dropped, as one
// host's ambiguous records are. Errors are warnings: whatever lineage could
// be read is still returned.
func LoadProjectLineage(ctx context.Context) (model.ProjectLineage, error) {
	lineage, err := LoadT3ProjectLineage(ctx)
	errs := []error{err}

	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return lineage, errors.Join(errs...)
	}
	candidates := make(rootCandidates)
	for _, host := range []struct {
		name string
		read func(context.Context, string, rootCandidates) error
	}{
		{"Paradev", readParadevWorktrees},
		{"Emdash", readEmdashWorktrees},
		{"Vibe Kanban", readVibeKanbanWorktrees},
		{"Claude Squad", readClaudeSquadWorktrees},
	} {
		if err := host.read(ctx, home, candidates); err != nil {
			errs = append(errs, fmt.Errorf("read %s worktree metadata: %w", host.name, err))
		}
	}
	for worktree, root := range candidates.unambiguous() {
		if existing, ok := lineage.WorktreeRoots[worktree]; ok && existing != root {
			delete(lineage.WorktreeRoots, worktree)
			continue
		}
		lineage.WorktreeRoots[worktree] = root
	}
	return lineage, errors.Join(errs...)
}

// rootCandidates collects every repo root a worktree path has been recorded
// under, so a reused path can be told apart from evidence.
type rootCandidates map[string]map[string]struct{}

func (c rootCandidates) add(worktree, root string) {
	worktree, worktreeOK := cleanAbsolutePath(worktree)
	root, rootOK := cleanAbsolutePath(root)
	if !worktreeOK || !rootOK || worktree == root {
		return
	}
	if c[worktree] == nil {
		c[worktree] = make(map[string]struct{})
	}
	c[worktree][root] = struct{}{}
}

func (c rootCandidates) unambiguous() map[string]string {
	roots := make(map[string]string, len(c))
	for worktree, candidates := range c {
		if len(candidates) != 1 {
			continue
		}
		for root := range candidates {
			roots[worktree] = root
		}
	}
	return roots
}

// Paradev (formerly Superset) keeps one host.db per organisation under its app
// home and tombstones archived workspaces instead of deleting them. The old
// ~/.superset home is a symlink to the new one once moved.
const paradevWorktreesQuery = `
SELECT workspaces.worktree_path, projects.repo_path
FROM workspaces
INNER JOIN projects ON projects.id = workspaces.project_id
WHERE workspaces.type = 'worktree'
  AND projects.deleted_at IS NULL
`

func readParadevWorktrees(ctx context.Context, home string, candidates rootCandidates) error {
	base := strings.TrimSpace(os.Getenv("SUPERSET_HOME_DIR"))
	if base == "" {
		base = filepath.Join(home, ".paradev")
		if !isDir(base) {
			base = filepath.Join(home, ".superset")
		}
	}
	orgs, err := os.ReadDir(filepath.Join(base, "host"))
	if err != nil {
		return nil
	}
	var errs []error
	for _, org := range orgs {
		dbPath := filepath.Join(base, "host", org.Name(), "host.db")
		if !isFile(dbPath) {
			continue
		}
		errs = append(errs, queryWorktreeRoots(ctx, dbPath, []string{"workspaces", "projects"}, paradevWorktreesQuery, candidates))
	}
	return errors.Join(errs...)
}

// Emdash keeps every workspace in one registry table. A worktree row points at
// its repository row through parent_id, and untracking a worktree keeps the
// row until a later purge.
const emdashWorktreesQuery = `
SELECT worktree.path, repository.path
FROM workspaces AS worktree
INNER JOIN workspaces AS repository ON repository.id = worktree.parent_id
WHERE worktree.kind = 'worktree'
  AND worktree.location = 'local'
  AND repository.location = 'local'
  AND worktree.path IS NOT NULL
  AND repository.path IS NOT NULL
`

func readEmdashWorktrees(ctx context.Context, home string, candidates rootCandidates) error {
	// emdash pins its userData to a dir named emdash whatever the build
	config, err := os.UserConfigDir()
	if err != nil {
		return nil
	}
	dbPath := filepath.Join(config, "emdash", "emdash4.db")
	if !isFile(dbPath) {
		return nil
	}
	return queryWorktreeRoots(ctx, dbPath, []string{"workspaces"}, emdashWorktreesQuery, candidates)
}

// Vibe Kanban gives each workspace a dir (container_ref) holding one worktree
// per repo, named after the repo, and keeps the row with worktree_deleted set
// once the worktree is cleaned up. An agent can also run in the workspace dir
// itself, which belongs to a repo only when the workspace has just one.
const vibeKanbanWorktreesQuery = `
SELECT workspaces.container_ref, repos.path, repos.name,
  (SELECT COUNT(*) FROM workspace_repos AS siblings WHERE siblings.workspace_id = workspaces.id)
FROM workspaces
INNER JOIN workspace_repos ON workspace_repos.workspace_id = workspaces.id
INNER JOIN repos ON repos.id = workspace_repos.repo_id
WHERE workspaces.container_ref IS NOT NULL
`

func readVibeKanbanWorktrees(ctx context.Context, home string, candidates rootCandidates) error {
	dbPath := filepath.Join(vibeKanbanDataDir(home), "db.v2.sqlite")
	if !isFile(dbPath) {
		return nil
	}
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, table := range []string{"workspaces", "workspace_repos", "repos"} {
		if ok, err := tableExists(ctx, db, table); err != nil || !ok {
			return err
		}
	}
	rows, err := db.QueryContext(ctx, vibeKanbanWorktreesQuery)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var dir, repo, name sql.NullString
		var repoCount int
		if err := rows.Scan(&dir, &repo, &name, &repoCount); err != nil {
			return err
		}
		workspaceDir, repoPath, repoName := dir.String, repo.String, name.String
		// a repo name is one path element; anything else is not this layout
		if repoName != "" && repoName == filepath.Base(repoName) && repoName != ".." {
			candidates.add(filepath.Join(workspaceDir, repoName), repoPath)
		}
		if repoCount == 1 {
			candidates.add(workspaceDir, repoPath)
		}
	}
	return rows.Err()
}

// vibeKanbanDataDir mirrors ProjectDirs::from("ai", "bloop", "vibe-kanban").
func vibeKanbanDataDir(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "ai.bloop.vibe-kanban")
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "bloop", "vibe-kanban", "data")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "vibe-kanban")
}

// Claude Squad lists its instances in state.json. Pausing an instance removes
// its worktree but keeps the record, so the path is gone from disk while its
// usage still belongs to the repo.
func readClaudeSquadWorktrees(_ context.Context, home string, candidates rootCandidates) error {
	data, err := os.ReadFile(filepath.Join(home, ".claude-squad", "state.json"))
	if err != nil {
		return nil
	}
	var state struct {
		Instances []struct {
			Worktree struct {
				RepoPath     string `json:"repo_path"`
				WorktreePath string `json:"worktree_path"`
			} `json:"worktree"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	for _, instance := range state.Instances {
		candidates.add(instance.Worktree.WorktreePath, instance.Worktree.RepoPath)
	}
	return nil
}

// queryWorktreeRoots reads (worktree, repo root) rows from a host database.
// A database without the expected tables is an older or newer layout, not an
// error worth a warning on every report.
func queryWorktreeRoots(ctx context.Context, dbPath string, tables []string, query string, candidates rootCandidates) error {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	for _, table := range tables {
		if ok, err := tableExists(ctx, db, table); err != nil || !ok {
			return err
		}
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var worktree, root sql.NullString
		if err := rows.Scan(&worktree, &root); err != nil {
			return err
		}
		candidates.add(worktree.String, root.String)
	}
	return rows.Err()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
