package ingest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Agent hosts other than T3 Code also run Claude Code and Codex under config
// dirs of their own, one per signed-in account. Those transcripts never reach
// ~/.claude or ~/.codex, so without these homes dagda misses the usage
// entirely. Copies shared between homes are dropped by the usual dedupe.

// hostClaudeHomes lists the Claude config dirs agent hosts create:
//   - ~/.claude-<slug>: Paradev's add-account login, and the common
//     hand-rolled multi-account setup
//   - <orca userData>/claude-profiles/<id>/home: Orca accounts
//
// Claude discovery keeps only the ones holding a projects dir.
func hostClaudeHomes(home string) []string {
	homes := prefixedDirs(home, ".claude-")
	if orca := orcaUserData(); orca != "" {
		homes = append(homes, childDirs(filepath.Join(orca, "claude-profiles"), "home")...)
	}
	slices.Sort(homes)
	return homes
}

// hostCodexHomes lists the CODEX_HOME dirs agent hosts create:
//   - ~/.codex-<slug>: Paradev's add-account login
//   - <orca userData>/codex-accounts/<id>/home and codex-runtime-home/home:
//     Orca accounts, which keep their own sessions until merged back
func hostCodexHomes(home string) []string {
	homes := prefixedDirs(home, ".codex-")
	if orca := orcaUserData(); orca != "" {
		homes = append(homes, childDirs(filepath.Join(orca, "codex-accounts"), "home")...)
		if dir := existingDir(filepath.Join(orca, "codex-runtime-home", "home")); dir != "" {
			homes = append(homes, dir)
		}
	}
	slices.Sort(homes)
	return homes
}

// orcaUserData mirrors Orca's getOrcaUserDataPath, which is Electron's
// userData for an app named orca.
func orcaUserData() string {
	if dir := strings.TrimSpace(os.Getenv("ORCA_USER_DATA_PATH")); dir != "" {
		return dir
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(config, "orca")
}

// prefixedDirs lists the dirs in parent whose names start with prefix.
func prefixedDirs(parent, prefix string) []string {
	entries, _ := os.ReadDir(parent)
	var dirs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			if dir := existingDir(filepath.Join(parent, entry.Name())); dir != "" {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

// childDirs lists parent/<each child>/sub where that is a dir.
func childDirs(parent, sub string) []string {
	entries, _ := os.ReadDir(parent)
	var dirs []string
	for _, entry := range entries {
		if dir := existingDir(filepath.Join(parent, entry.Name(), sub)); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
