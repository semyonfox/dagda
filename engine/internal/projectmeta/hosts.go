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

// Paradev keeps archived workspace rows, and its old Superset directory can link to the new one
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
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, org := range orgs {
		dbPath := filepath.Join(base, "host", org.Name(), "host.db")
		ok, err := regularFile(dbPath)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		errs = append(errs, queryWorktreeRoots(ctx, dbPath, []string{"workspaces", "projects"}, paradevWorktreesQuery, candidates))
	}
	return errors.Join(errs...)
}

// Emdash links worktrees to repositories by parent_id and retains untracked rows until purge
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
	ok, err := regularFile(dbPath)
	if err != nil || !ok {
		return err
	}
	return queryWorktreeRoots(ctx, dbPath, []string{"workspaces"}, emdashWorktreesQuery, candidates)
}

// the Vibe Kanban workspace directory itself is attributable only when it holds one repo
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
	ok, err := regularFile(dbPath)
	if err != nil || !ok {
		return err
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

// Claude Squad keeps paused instance records after it removes their worktrees
func readClaudeSquadWorktrees(_ context.Context, home string, candidates rootCandidates) error {
	data, err := os.ReadFile(filepath.Join(home, ".claude-squad", "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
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

func regularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
