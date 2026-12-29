package ingest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (d *discovery) hostClaudeHomes(home string) []string {
	homes := d.prefixedDirs(home, ".claude-")
	if orca := orcaUserData(); orca != "" {
		homes = append(homes, childDirs(filepath.Join(orca, "claude-profiles"), "home")...)
	}
	slices.Sort(homes)
	return homes
}

func (d *discovery) hostCodexHomes(home string) []string {
	homes := d.prefixedDirs(home, ".codex-")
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

// the callers sort the few matches, so skip sorting the whole directory
func dirNames(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return names
}

func (d *discovery) prefixedDirs(parent, prefix string) []string {
	if d.homeEntries == nil {
		d.homeEntries = dirNames(parent)
	}
	var dirs []string
	for _, entry := range d.homeEntries {
		if strings.HasPrefix(entry, prefix) {
			if dir := existingDir(filepath.Join(parent, entry)); dir != "" {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}

func childDirs(parent, sub string) []string {
	var dirs []string
	for _, entry := range dirNames(parent) {
		if dir := existingDir(filepath.Join(parent, entry, sub)); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
