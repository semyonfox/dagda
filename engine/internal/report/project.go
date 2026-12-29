package report

import (
	"cmp"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const (
	maxGitPointerBytes = 4096
	// git adds a section per tracked branch, so a busy clone's config is large
	maxGitConfigBytes = 1 << 20
)

type projectRef struct {
	key      string
	raw      string
	excluded bool
}

type projectCatalog struct {
	chunks []projectChunk

	byTurn         map[projectLookup]projectRef
	labels         map[string]string
	sessionRoots   map[model.ProjectSession]string
	persistedRoots []projectRootMapping
	movedRoots     []projectRootMapping
	home           string
	// remoteRoots maps a normalised origin URL to the local checkout of it
	remoteRoots map[string]string
}

type projectLookup struct {
	raw         string
	commandDir  string
	sessionRoot string
	remote      string
}

// maxMoveHops bounds chained moves such as Windows to Linux to a new folder.
const maxMoveHops = 8

type projectRootMapping struct {
	path string
	root string
}

func newProjectCatalog(turns []*model.Record, lineage model.ProjectLineage) *projectCatalog {
	c := &projectCatalog{
		byTurn:         make(map[projectLookup]projectRef),
		labels:         make(map[string]string),
		sessionRoots:   normalizeSessionRoots(lineage.SessionRoots),
		persistedRoots: normalizeProjectRoots(lineage.WorktreeRoots),
		movedRoots:     normalizeMovedRoots(lineage.MovedRoots),
	}
	if home, err := os.UserHomeDir(); err == nil {
		c.home = normalizeProjectPath(home)
	}
	c.remoteRoots = map[string]string{}
	c.chunks = make([]projectChunk, chunksOf(len(turns)))
	eachChunk(len(turns), func(chunk, from, to int) {
		c.chunks[chunk] = c.lookups(turns[from:to])
	})
	c.resolveChunks(false)
	c.resolveChunks(true)
	c.buildLabels()
	return c
}

// projectChunk holds the projects of one chunk of turns. There are few of them,
// so each is looked up once and the turns only say which one is theirs.
type projectChunk struct {
	turns   []int32
	lookups []projectLookup
	refs    []projectRef
}

func (c *projectCatalog) lookups(turns []*model.Record) projectChunk {
	out := projectChunk{turns: make([]int32, len(turns))}
	seen := map[projectLookup]int32{}
	var last projectLookup
	at := int32(-1)
	for i, t := range turns {
		if lookup := c.lookup(t); at < 0 || lookup != last {
			known, ok := seen[lookup]
			if !ok {
				known = int32(len(out.lookups))
				seen[lookup] = known
				out.lookups = append(out.lookups, lookup)
			}
			last, at = lookup, known
		}
		out.turns[i] = at
	}
	out.refs = make([]projectRef, len(out.lookups))
	return out
}

// resolveChunks finds the projects of local or of imported calls. Local ones go
// first, so an imported call can find a checkout of its repository here.
func (c *projectCatalog) resolveChunks(imported bool) {
	hasImports := slices.ContainsFunc(c.chunks, func(chunk projectChunk) bool {
		return slices.ContainsFunc(chunk.lookups, func(l projectLookup) bool { return l.remote != "" })
	})
	checked := map[string]bool{}
	for _, chunk := range c.chunks {
		for i, lookup := range chunk.lookups {
			if (lookup.remote != "") != imported {
				continue
			}
			ref := c.find(lookup)
			chunk.refs[i] = ref
			if imported || !hasImports || checked[ref.key] {
				continue
			}
			checked[ref.key] = true
			if remote := originRemote(ref.key); remote != "" && c.remoteRoots[remote] == "" {
				c.remoteRoots[remote] = ref.key
			}
		}
	}
}

// at returns the project of the nth turn the catalog was made from.
func (c *projectCatalog) at(n int) projectRef {
	if c == nil {
		return projectRef{}
	}
	chunk := &c.chunks[n/chunkSize]
	return chunk.refs[chunk.turns[n%chunkSize]]
}

func (c *projectCatalog) lookup(turn *model.Record) projectLookup {
	sessionRoot := ""
	if len(c.sessionRoots) > 0 {
		sessionRoot = c.sessionRoots[model.ProjectSession{Agent: turn.Agent, SessionID: turn.SessionID}]
	}
	return projectLookup{raw: turn.Project, commandDir: turn.CommandDir, sessionRoot: sessionRoot, remote: turn.ProjectRemote}
}

func (c *projectCatalog) ref(turn *model.Record) projectRef { return c.find(c.lookup(turn)) }

func (c *projectCatalog) find(lookup projectLookup) projectRef {
	if ref, ok := c.byTurn[lookup]; ok {
		return ref
	}

	ref := projectRef{raw: lookup.raw}
	normalized := normalizeProjectPath(lookup.raw)
	root, inRepo := c.resolve(normalized)
	if lookup.sessionRoot != "" {
		ref.key = lookup.sessionRoot
	} else if inRepo {
		ref.key = root
	} else if commandRoot, ok := c.resolve(normalizeProjectPath(lookup.commandDir)); ok {
		ref.key, ref.raw = commandRoot, lookup.commandDir
	} else if lookup.remote != "" {
		// another machine's checkout: join this machine's clone of the same
		// repository, or group under the repository itself
		ref.key = cmp.Or(c.remoteRoots[lookup.remote], lookup.remote)
	} else if root != "" {
		ref.key = root
	} else if normalized == "" {
		ref.key = "(unknown)"
	} else {
		ref.key = normalized
	}
	c.byTurn[lookup] = ref
	return ref
}

// ADR-0003
func (c *projectCatalog) resolve(projectPath string) (root string, inRepo bool) {
	if projectPath == "" {
		return "", false
	}
	current := projectPath
	for range maxMoveHops {
		if root, ok := discoverGitFamily(current); ok {
			return root, true
		}
		if root, ok := c.persistedRoot(current); ok {
			return root, true
		}
		if localDirExists(current) {
			break
		}
		next, ok := c.movedPath(current)
		if !ok {
			break
		}
		current = next
	}
	if ancestor, ok := nearestExistingDir(current); ok {
		if root, ok := discoverGitFamily(ancestor); ok {
			return root, true
		}
	}
	// a moved project that is not a checkout still groups at its new home
	if current != projectPath && localDirExists(current) {
		return current, false
	}
	return "", false
}

func (c *projectCatalog) movedPath(projectPath string) (string, bool) {
	for _, mapping := range c.movedRoots {
		if projectPathWithin(projectPath, mapping.path) {
			return normalizeProjectPath(mapping.root + "/" + projectPath[len(mapping.path):]), true
		}
	}
	return "", false
}

// prefer the most specific recorded move and reject ambiguous filesystem-root moves
func normalizeMovedRoots(roots map[string]string) []projectRootMapping {
	out := make([]projectRootMapping, 0, len(roots))
	for rawPath, rawRoot := range roots {
		projectPath, projectRoot := normalizeProjectPath(rawPath), normalizeProjectPath(rawRoot)
		if projectPath == "" || projectRoot == "" || projectPath == projectRoot || len(projectPathParts(projectPath)) < 2 {
			continue
		}
		out = append(out, projectRootMapping{path: projectPath, root: projectRoot})
	}
	sortLongestPathFirst(out)
	return out
}

// lookups take the first match, so the most specific mapping has to come first
func sortLongestPathFirst(mappings []projectRootMapping) {
	slices.SortFunc(mappings, func(a, b projectRootMapping) int {
		return cmp.Or(cmp.Compare(len(b.path), len(a.path)), cmp.Compare(a.path, b.path))
	})
}

func localDirExists(normalized string) bool {
	local, ok := localProjectPath(normalized)
	if !ok {
		return false
	}
	info, err := os.Stat(local)
	return err == nil && info.IsDir()
}

func nearestExistingDir(normalized string) (string, bool) {
	local, ok := localProjectPath(normalized)
	if !ok {
		return "", false
	}
	for dir := local; ; {
		if info, err := os.Stat(dir); err == nil {
			return normalizeProjectPath(filepath.ToSlash(dir)), info.IsDir()
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

func normalizeSessionRoots(roots map[model.ProjectSession]string) map[model.ProjectSession]string {
	out := make(map[model.ProjectSession]string, len(roots))
	for session, rawRoot := range roots {
		if session.Agent == "" || session.SessionID == "" {
			continue
		}
		root := normalizeProjectRoot(rawRoot)
		if root != "" {
			out[session] = root
		}
	}
	return out
}

func normalizeProjectRoot(raw string) string {
	root := normalizeProjectPath(raw)
	if root == "" {
		return ""
	}
	if family, ok := discoverGitFamily(root); ok {
		return family
	}
	return root
}

func normalizeProjectRoots(roots map[string]string) []projectRootMapping {
	type candidates struct {
		path  string
		roots map[string]string
	}
	byPath := make(map[string]*candidates, len(roots))
	for rawPath, rawRoot := range roots {
		projectPath := normalizeProjectPath(rawPath)
		projectRoot := normalizeProjectRoot(rawRoot)
		if projectPath == "" || projectRoot == "" {
			continue
		}
		pathIdentity := projectPathIdentity(projectPath)
		entry := byPath[pathIdentity]
		if entry == nil {
			entry = &candidates{path: projectPath, roots: make(map[string]string)}
			byPath[pathIdentity] = entry
		} else if projectPath < entry.path {
			entry.path = projectPath
		}
		rootIdentity := projectPathIdentity(projectRoot)
		if previous, ok := entry.roots[rootIdentity]; !ok || projectRoot < previous {
			entry.roots[rootIdentity] = projectRoot
		}
	}

	out := make([]projectRootMapping, 0, len(byPath))
	for _, candidates := range byPath {
		// reject aliases that normalise to the same path but point to different repositories
		if len(candidates.roots) != 1 {
			continue
		}
		for _, root := range candidates.roots {
			out = append(out, projectRootMapping{path: candidates.path, root: root})
		}
	}
	sortLongestPathFirst(out)
	return out
}

func projectPathIdentity(projectPath string) string {
	if isWindowsVolumePath(projectPath) {
		return strings.ToLower(projectPath)
	}
	return projectPath
}

func (c *projectCatalog) persistedRoot(projectPath string) (string, bool) {
	for _, mapping := range c.persistedRoots {
		if projectPathWithin(projectPath, mapping.path) {
			return mapping.root, true
		}
	}
	return "", false
}

func projectPathWithin(projectPath, ancestor string) bool {
	left, right := projectPath, ancestor
	if isWindowsVolumePath(left) && isWindowsVolumePath(right) {
		left, right = strings.ToLower(left), strings.ToLower(right)
	}
	if left == right {
		return true
	}
	if right == "/" {
		return strings.HasPrefix(left, "/")
	}
	// compared in place: this runs for every path against every worktree
	// record, and building right+"/" each time was most of a report's garbage
	right = strings.TrimSuffix(right, "/")
	return len(left) > len(right) && left[len(right)] == '/' && strings.HasPrefix(left, right)
}

func (c *projectCatalog) label(key string) string {
	if label, ok := c.labels[key]; ok {
		return label
	}
	return projectBaseLabel(key, c.home)
}

func (c *projectCatalog) buildLabels() {
	byBase := make(map[string][]string)
	for _, ref := range c.byTurn {
		base := projectBaseLabel(ref.key, c.home)
		byBase[base] = append(byBase[base], ref.key)
	}
	for base, keys := range byBase {
		keys = uniqueSorted(keys)
		if len(keys) == 1 {
			c.labels[keys[0]] = base
			continue
		}

		maxDepth := 2
		for _, key := range keys {
			maxDepth = max(maxDepth, len(projectPathParts(key)))
		}
		remaining := keys
		for depth := 2; len(remaining) > 0 && depth <= maxDepth; depth++ {
			labels := make(map[string]int, len(keys))
			candidates := make(map[string]string, len(remaining))
			for _, key := range remaining {
				candidate := projectPathSuffix(key, depth)
				candidates[key] = candidate
				labels[candidate]++
			}
			next := make([]string, 0, len(remaining))
			for _, key := range remaining {
				if labels[candidates[key]] == 1 {
					c.labels[key] = candidates[key]
				} else {
					next = append(next, key)
				}
			}
			remaining = next
		}
		for _, key := range remaining {
			c.labels[key] = key
		}
	}
}

func normalizeProjectPath(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	p := strings.ReplaceAll(raw, `\`, "/")
	unc := strings.HasPrefix(p, "//")
	p = path.Clean(p)
	if unc && !strings.HasPrefix(p, "//") {
		p = "//" + strings.TrimPrefix(p, "/")
	}
	if isWindowsVolumePath(p) {
		p = strings.ToUpper(p[:1]) + p[1:]
		if len(p) == 2 {
			p += "/"
		}
	}
	return p
}

func isWindowsVolumePath(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}

// discoverGitFamily returns the normal checkout root or, for a linked
// worktree, the main checkout root named by Git's commondir metadata.
func discoverGitFamily(normalized string) (string, bool) {
	local, ok := localProjectPath(normalized)
	if !ok {
		return "", false
	}
	info, err := os.Stat(local)
	if err != nil || !info.IsDir() {
		return "", false
	}

	for dir := local; ; {
		marker := filepath.Join(dir, ".git")
		if info, err := os.Stat(marker); err == nil {
			switch {
			case info.IsDir():
				return normalizeProjectPath(filepath.ToSlash(dir)), true
			case info.Mode().IsRegular():
				if mainRoot, ok := linkedWorktreeRoot(marker); ok {
					return normalizeProjectPath(filepath.ToSlash(mainRoot)), true
				}
				if validGitPointer(marker) {
					return normalizeProjectPath(filepath.ToSlash(dir)), true
				}
				return "", false
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

func localProjectPath(normalized string) (string, bool) {
	// A Windows or UNC path recorded on a different host must not be probed as
	// a relative Linux path. It remains a lexical group instead.
	if filepath.Separator == '/' && (isWindowsVolumePath(normalized) || strings.HasPrefix(normalized, "//")) {
		return "", false
	}
	local := filepath.FromSlash(normalized)
	if !filepath.IsAbs(local) {
		return "", false
	}
	return local, true
}

func linkedWorktreeRoot(dotGit string) (string, bool) {
	gitDir, ok := gitDirFromFile(dotGit)
	if !ok {
		return "", false
	}

	commonDir, ok := readSmallFile(filepath.Join(gitDir, "commondir"), maxGitPointerBytes)
	if !ok {
		return "", false
	}
	commonDir = strings.TrimSpace(commonDir)
	if commonDir == "" {
		return "", false
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	if filepath.Base(commonDir) != ".git" {
		return "", false
	}
	return filepath.Dir(commonDir), true
}

func validGitPointer(dotGit string) bool {
	gitDir, ok := gitDirFromFile(dotGit)
	if !ok {
		return false
	}
	info, err := os.Stat(gitDir)
	return err == nil && info.IsDir()
}

func gitDirFromFile(dotGit string) (string, bool) {
	pointer, ok := readSmallFile(dotGit, maxGitPointerBytes)
	if !ok {
		return "", false
	}
	const prefix = "gitdir:"
	pointer = strings.TrimSpace(pointer)
	if !strings.HasPrefix(pointer, prefix) {
		return "", false
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(pointer, prefix))
	if gitDir == "" {
		return "", false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(filepath.Dir(dotGit), gitDir)
	}
	return filepath.Clean(gitDir), true
}

func readSmallFile(name string, limit int) (string, bool) {
	f, err := os.Open(name)
	if err != nil {
		return "", false
	}
	defer f.Close()

	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(b) > limit {
		return "", false
	}
	return string(b), true
}

func projectBaseLabel(key, home string) string {
	switch {
	case key == "(unknown)", key == "":
		return "(unknown)"
	case home != "" && key == home:
		return "~"
	case key == "/":
		return "/"
	case isWindowsVolumePath(key) && len(key) == 3 && key[2] == '/':
		return key
	}
	if base := path.Base(key); base != "." && base != "/" {
		return base
	}
	return key
}

func projectPathParts(key string) []string {
	if key == "(unknown)" || key == "/" {
		return []string{key}
	}
	parts := strings.Split(strings.Trim(key, "/"), "/")
	if len(parts) == 1 && parts[0] == "" {
		return []string{key}
	}
	return parts
}

func projectPathSuffix(key string, depth int) string {
	if key == "(unknown)" || key == "/" {
		return key
	}
	parts := projectPathParts(key)
	if len(parts) <= depth {
		return key
	}
	return strings.Join(parts[len(parts)-depth:], "/")
}

func uniqueSorted(items []string) []string {
	slices.Sort(items)
	return slices.Compact(items)
}
