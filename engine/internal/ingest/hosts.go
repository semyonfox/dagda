package ingest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func hostClaudeHomes(home string) []string {
	homes := prefixedDirs(home, ".claude-")
	if orca := orcaUserData(); orca != "" {
		homes = append(homes, childDirs(filepath.Join(orca, "claude-profiles"), "home")...)
	}
	slices.Sort(homes)
	return homes
}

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
