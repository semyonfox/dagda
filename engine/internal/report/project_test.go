package report

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func makeGitFamily(t *testing.T) (main, nested, worktree string) {
	t.Helper()
	base := t.TempDir()
	main = filepath.Join(base, "main")
	nested = filepath.Join(main, "engine")
	worktree = filepath.Join(base, "linked")
	gitDir := filepath.Join(main, ".git", "worktrees", "linked")
	for _, dir := range []string{filepath.Join(main, ".git"), nested, worktree, gitDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitDir+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../..\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return main, nested, worktree
}

func TestProjectCatalogNormalizesPathsAndUsesGitFamilies(t *testing.T) {
	main, nested, worktree := makeGitFamily(t)
	turns := []*model.Turn{{Project: main}, {Project: nested}, {Project: worktree}}
	catalog := newProjectCatalog(recordsOf(turns), model.ProjectLineage{})
	want := normalizeProjectPath(main)
	for _, raw := range []string{main, nested, worktree} {
		if got := catalog.ref(recordOf(&model.Turn{Project: raw})).key; got != want {
			t.Errorf("project key for %q = %q, want %q", raw, got, want)
		}
	}

	for raw, want := range map[string]string{
		`c:\Users\u\repo\.\src\..`: "C:/Users/u/repo",
		`C:/Users/u/repo/`:         "C:/Users/u/repo",
		"/work//repo/./engine/..":  "/work/repo",
	} {
		if got := normalizeProjectPath(raw); got != want {
			t.Errorf("normalizeProjectPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestProjectCatalogDoesNotTrustMalformedGitPointer(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("not a Git pointer\n"), 0600); err != nil {
		t.Fatal(err)
	}

	catalog := newProjectCatalog(recordsOf([]*model.Turn{{Project: nested}}), model.ProjectLineage{})
	if got, want := catalog.ref(recordOf(&model.Turn{Project: nested})).key, normalizeProjectPath(nested); got != want {
		t.Errorf("malformed .git grouped %q, want raw path %q", got, want)
	}
}

func TestProjectCatalogKeepsSameBasenameFamiliesSeparateAndLabelsThem(t *testing.T) {
	catalog := newProjectCatalog(recordsOf([]*model.Turn{
		{Project: "/missing/personal/api"},
		{Project: "/missing/work/api"},
		{Project: "/a/products/swim"},
		{Project: "/b/products/swim"},
		{Project: "/c/personal/swim"},
	}), model.ProjectLineage{})
	personal := catalog.ref(recordOf(&model.Turn{Project: "/missing/personal/api"}))
	work := catalog.ref(recordOf(&model.Turn{Project: "/missing/work/api"}))
	if personal.key == work.key {
		t.Fatalf("same-basename paths were merged: %q", personal.key)
	}
	if got := catalog.label(personal.key); got != "personal/api" {
		t.Errorf("personal label = %q, want personal/api", got)
	}
	if got := catalog.label(work.key); got != "work/api" {
		t.Errorf("work label = %q, want work/api", got)
	}
	if got := catalog.label(catalog.ref(recordOf(&model.Turn{Project: "/c/personal/swim"})).key); got != "personal/swim" {
		t.Errorf("shortest unique label = %q, want personal/swim", got)
	}
}

func TestProjectBuildGroupsGitFamilyAndRetainsRecordedPaths(t *testing.T) {
	main, nested, worktree := makeGitFamily(t)
	turns := []*model.Turn{
		turn("main", "cheap", main, local(2026, time.August, 1, 10, 0), 1_000_000),
		turn("nested", "cheap", nested, local(2026, time.August, 1, 11, 0), 2_000_000),
		turn("worktree", "cheap", worktree, local(2026, time.August, 1, 12, 0), 3_000_000),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, []Dimension{DimProject})
	if len(rep.ByProject) != 1 {
		t.Fatalf("project buckets = %d, want 1: %+v", len(rep.ByProject), rep.ByProject)
	}
	b := rep.ByProject[0]
	if want := normalizeProjectPath(main); b.Key != want {
		t.Errorf("project key = %q, want %q", b.Key, want)
	}
	if b.Label != "main" {
		t.Errorf("project label = %q, want main", b.Label)
	}
	wantPaths := []string{main, nested, worktree}
	sort.Strings(wantPaths)
	if len(b.ProjectPaths) != len(wantPaths) {
		t.Fatalf("project paths = %v, want %v", b.ProjectPaths, wantPaths)
	}
	for i := range wantPaths {
		if b.ProjectPaths[i] != wantPaths[i] {
			t.Errorf("project paths = %v, want %v", b.ProjectPaths, wantPaths)
			break
		}
	}
	if len(rep.Series) != 1 || len(rep.Series[0].Breakdown) != 1 {
		t.Fatalf("nested project grouping = %+v", rep.Series)
	}
	nestedBucket := rep.Series[0].Breakdown[0]
	if nestedBucket.Key != b.Key || nestedBucket.Label != b.Label {
		t.Errorf("nested project = %+v, want key/label from %+v", nestedBucket, b)
	}
}

func TestProjectFilterMatchesFamilyAndExactRecordedPath(t *testing.T) {
	main, nested, _ := makeGitFamily(t)
	turns := []*model.Turn{
		turn("main", "cheap", main, local(2026, time.August, 1, 10, 0), 1),
		turn("nested", "cheap", nested, local(2026, time.August, 1, 11, 0), 1),
	}
	if got := Build(recordsOf(turns), tbl(), Filter{Projects: []string{filepath.Base(main)}}, Daily, 0, nil).MatchedTurns; got != 2 {
		t.Errorf("family filter matched %d turns, want 2", got)
	}
	if got := Build(recordsOf(turns), tbl(), Filter{Projects: []string{nested}}, Daily, 0, nil).MatchedTurns; got != 1 {
		t.Errorf("exact CWD filter matched %d turns, want 1", got)
	}
}

func TestProjectFilterAcceptsPrintedLabelsAndLooseQueries(t *testing.T) {
	at := local(2026, time.August, 1, 10, 0)
	turns := []*model.Turn{
		turn("a", "cheap", "/work/apps/orbit", at, 1),
		turn("b", "cheap", "/work/runs/orbit", at, 1),
		turn("c", "cheap", "/work/OrbitMaps", at, 1),
		turn("d", "cheap", "/work/labs/heron-notes", at, 1),
	}
	for _, tc := range []struct {
		query string
		how   string
		turns int
	}{
		{"apps/orbit", "label", 1},
		// strict rules win, so a folder name never widens to OrbitMaps
		{"orbit", "exact", 2},
		{"heron", "contains", 1},
		{"orbtimaps", "typo", 1},
		{"nope", "none", 0},
	} {
		rep := Build(recordsOf(turns), tbl(), Filter{Projects: []string{tc.query}}, Daily, 0, nil)
		if rep.MatchedTurns != tc.turns || len(rep.FilterMatches) != 1 || rep.FilterMatches[0].How != tc.how {
			t.Errorf("%q matched %d turns via %+v, want %d via %s", tc.query, rep.MatchedTurns, rep.FilterMatches, tc.turns, tc.how)
		}
	}
}

func TestProjectBuildUsesPersistedRootForDeletedWorktreeAndNestedCWD(t *testing.T) {
	base := t.TempDir()
	main := filepath.Join(base, "main")
	worktree := filepath.Join(base, "deleted-worktree")
	nested := filepath.Join(worktree, "engine", "internal")
	if err := os.MkdirAll(filepath.Join(main, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	turns := []*model.Turn{
		turn("worktree", "cheap", worktree, local(2026, time.August, 1, 10, 0), 1),
		turn("nested", "cheap", nested, local(2026, time.August, 1, 11, 0), 1),
	}
	lineage := model.ProjectLineage{WorktreeRoots: map[string]string{worktree: main}}

	rep := BuildWithProjectLineage(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil, lineage)
	if len(rep.ByProject) != 1 {
		t.Fatalf("project buckets = %d, want 1: %+v", len(rep.ByProject), rep.ByProject)
	}
	if got, want := rep.ByProject[0].Key, normalizeProjectPath(main); got != want {
		t.Errorf("project key = %q, want %q", got, want)
	}
	wantPaths := []string{nested, worktree}
	sort.Strings(wantPaths)
	if got := rep.ByProject[0].ProjectPaths; len(got) != len(wantPaths) || got[0] != wantPaths[0] || got[1] != wantPaths[1] {
		t.Errorf("project paths = %v, want %v", got, wantPaths)
	}

	if got := BuildWithProjectLineage(recordsOf(turns), tbl(), Filter{Projects: []string{filepath.Base(main)}}, Daily, 0, nil, lineage).MatchedTurns; got != 2 {
		t.Errorf("family filter matched %d turns, want 2", got)
	}
	if got := BuildWithProjectLineage(recordsOf(turns), tbl(), Filter{Projects: []string{nested}}, Daily, 0, nil, lineage).MatchedTurns; got != 1 {
		t.Errorf("exact nested CWD filter matched %d turns, want 1", got)
	}
}

func TestProjectPersistedRootsUseLongestPathBoundaryMatch(t *testing.T) {
	lineage := model.ProjectLineage{WorktreeRoots: map[string]string{
		"/deleted/worktree":        "/repos/outer",
		"/deleted/worktree/nested": "/repos/inner",
	}}
	catalog := newProjectCatalog(recordsOf([]*model.Turn{
		{Project: "/deleted/worktree/nested/src"},
		{Project: "/deleted/worktree-other"},
	}), lineage)
	if got := catalog.ref(recordOf(&model.Turn{Project: "/deleted/worktree/nested/src"})).key; got != "/repos/inner" {
		t.Errorf("longest mapped ancestor resolved to %q, want /repos/inner", got)
	}
	if got := catalog.ref(recordOf(&model.Turn{Project: "/deleted/worktree-other"})).key; got != "/deleted/worktree-other" {
		t.Errorf("non-boundary prefix resolved to %q", got)
	}
}

func TestProjectPersistedRootsRejectCaseInsensitiveWindowsAmbiguity(t *testing.T) {
	lineage := model.ProjectLineage{WorktreeRoots: map[string]string{
		`C:\Worktrees\App`: `C:\Repos\One`,
		`c:\worktrees\app`: `C:\Repos\Two`,
	}}
	turn := model.Turn{Project: `C:\Worktrees\App\src`}
	catalog := newProjectCatalog(recordsOf([]*model.Turn{&turn}), lineage)
	if got, want := catalog.ref(recordOf(&turn)).key, `C:/Worktrees/App/src`; got != want {
		t.Errorf("ambiguous Windows alias resolved to %q, want raw path %q", got, want)
	}
}

func TestProjectLiveGitMetadataWinsOverPersistedRoot(t *testing.T) {
	main, _, worktree := makeGitFamily(t)
	catalog := newProjectCatalog(
		recordsOf([]*model.Turn{{Project: worktree}}),
		model.ProjectLineage{WorktreeRoots: map[string]string{worktree: "/wrong/persisted/root"}},
	)
	if got, want := catalog.ref(recordOf(&model.Turn{Project: worktree})).key, normalizeProjectPath(main); got != want {
		t.Errorf("live Git root = %q, want %q", got, want)
	}
}

func TestProjectSessionLineageWinsOverLiveGitAndPathAlias(t *testing.T) {
	main, _, worktree := makeGitFamily(t)
	turn := model.Turn{Agent: model.AgentCodex, SessionID: "codex-session", Project: worktree}
	lineage := model.ProjectLineage{
		SessionRoots: map[model.ProjectSession]string{
			{Agent: model.AgentCodex, SessionID: "codex-session"}: "/repos/session-root",
		},
		WorktreeRoots: map[string]string{worktree: "/repos/path-root"},
	}
	catalog := newProjectCatalog(recordsOf([]*model.Turn{&turn}), lineage)
	if got := catalog.ref(recordOf(&turn)).key; got != "/repos/session-root" {
		t.Errorf("session root = %q, want /repos/session-root (live root was %q)", got, main)
	}

	otherSession := turn
	otherSession.SessionID = "other"
	if got, want := catalog.ref(recordOf(&otherSession)).key, normalizeProjectPath(main); got != want {
		t.Errorf("unmapped session root = %q, want live Git root %q", got, want)
	}
}

func TestProjectFilterMatchesSessionLineageWithoutRecordedCWD(t *testing.T) {
	turnWithNoCWD := turn("session", "cheap", "", local(2026, time.August, 1, 10, 0), 1)
	turnWithNoCWD.Agent = model.AgentCodex
	turnWithNoCWD.SessionID = "session"
	turns := []*model.Turn{turnWithNoCWD}
	lineage := model.ProjectLineage{SessionRoots: map[model.ProjectSession]string{
		{Agent: model.AgentCodex, SessionID: "session"}: "/repos/session-root",
	}}
	filter := Filter{Projects: []string{"session-root"}}
	if got := BuildWithProjectLineage(recordsOf(turns), tbl(), filter, Daily, 0, nil, lineage).MatchedTurns; got != 1 {
		t.Errorf("session-root filter matched %d turns, want 1", got)
	}
}

func TestProjectSortingUsesCostThenTokensThenLabel(t *testing.T) {
	turns := []*model.Turn{
		turn("alpha", "cheap", "/missing/alpha", local(2026, time.August, 1, 10, 0), 1_000_000),
		turn("zeta", "cheap", "/missing/zeta", local(2026, time.August, 1, 11, 0), 1_000_000),
		turn("small", "dear", "/missing/small", local(2026, time.August, 1, 12, 0), 10_000),
	}
	rows := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil).ByProject
	if len(rows) != 3 {
		t.Fatalf("project rows = %d, want 3", len(rows))
	}
	for i, want := range []string{"alpha", "zeta", "small"} {
		if rows[i].Label != want {
			t.Errorf("row %d label = %q, want %q", i, rows[i].Label, want)
		}
	}
}

func TestNormalizeRemoteJoinsSpellingsOfOneRepo(t *testing.T) {
	for _, raw := range []string{
		"git@github.com:Owner/repo.git",
		"https://github.com/Owner/repo",
		"https://x-access-token:secret@GitHub.com/Owner/repo.git/",
		"ssh://git@github.com:22/Owner/repo.git",
	} {
		if got := NormalizeRemote(raw); got != "github.com/Owner/repo" {
			t.Errorf("%s -> %q", raw, got)
		}
	}
	for _, raw := range []string{"", "/srv/git/repo.git", "file:///srv/git/repo", "../repo"} {
		if got := NormalizeRemote(raw); got != "" {
			t.Errorf("%s should have no remote key, got %q", raw, got)
		}
	}
}

func TestImportedProjectJoinsLocalCloneOfSameRemote(t *testing.T) {
	main, _, _ := makeGitFamily(t)
	config := "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:owner/repo.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"
	if err := os.WriteFile(filepath.Join(main, ".git", "config"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	turns := []*model.Turn{
		{Key: "here", Agent: "claude", Model: "cheap", Timestamp: at, Project: main, Usage: model.Usage{Output: 1}},
		// the laptop keeps the same repository somewhere this machine doesn't have
		{Key: "laptop", Agent: "claude", Model: "cheap", Timestamp: at, Project: "/Users/someone/code/repo", ProjectRemote: "https://github.com/owner/repo", Usage: model.Usage{Output: 2}},
		{Key: "other", Agent: "claude", Model: "cheap", Timestamp: at, Project: "/Users/someone/code/tool", ProjectRemote: "github.com/owner/tool", Usage: model.Usage{Output: 4}},
	}
	// AttachRemotes and the export normalise first, as an import would see
	turns[1].ProjectRemote = NormalizeRemote(turns[1].ProjectRemote)
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil)
	if len(rep.ByProject) != 2 {
		t.Fatalf("projects = %+v", rep.ByProject)
	}
	byKey := map[string]int64{}
	for _, b := range rep.ByProject {
		byKey[b.Key] = b.Usage.Output
	}
	if byKey[normalizeProjectPath(main)] != 3 || byKey["github.com/owner/tool"] != 4 {
		t.Errorf("projects = %v", byKey)
	}

	local := recordsOf([]*model.Turn{turns[0]})
	AttachRemotes(local, model.ProjectLineage{})
	if local[0].ProjectRemote != "github.com/owner/repo" {
		t.Errorf("export remote = %q", local[0].ProjectRemote)
	}
}
