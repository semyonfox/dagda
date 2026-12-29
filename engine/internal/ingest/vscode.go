package ingest

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// remote VS Code extensions keep data on the remote side under their server directory
type vscodeEditor struct {
	product, server string
	fork            bool
}

var vscodeEditors = []vscodeEditor{
	{product: "Code", server: ".vscode-server"},
	{product: "Code - Insiders", server: ".vscode-server-insiders"},
	{product: "Code - OSS"},
	{product: "VSCodium", server: ".vscodium-server"},
	{server: ".vscode-remote"},
	{product: "Cursor", server: ".cursor-server", fork: true},
	{product: "Windsurf", server: ".windsurf-server", fork: true},
	{product: "Trae", server: ".trae-server", fork: true},
}

// stable root order keeps scan cache keys stable
var flatpakVSCode = [][2]string{
	{"com.visualstudio.code", "Code"},
	{"com.visualstudio.code-insiders", "Code - Insiders"},
	{"com.vscodium.codium", "VSCodium"},
}

func (d *discovery) vscodeUserDirs(forks bool) []string {
	if d.editorDirs != nil && (forks || len(d.editorDirs) == 0) {
		return d.editorDirs
	}
	config, _ := os.UserConfigDir()
	dirs := vscodeUserDirsFor(runtime.GOOS, homeDir(), config, forks)
	if d.editorDirs != nil {
		// forks have their own storage, so exclude them from Copilot
		return slices.DeleteFunc(dirs, func(dir string) bool { return !slices.Contains(d.editorDirs, dir) })
	}
	dirs = slices.DeleteFunc(dirs, func(dir string) bool { return existingDir(dir) == "" })
	if forks {
		d.editorDirs = dirs
	}
	return dirs
}

func vscodeUserDirsFor(goos, home, config string, forks bool) []string {
	var dirs []string
	add := func(dir string) {
		for _, seen := range dirs {
			if seen == dir {
				return
			}
		}
		dirs = append(dirs, dir)
	}
	if config == "" && goos == "windows" && home != "" {
		config = filepath.Join(home, "AppData", "Roaming")
	}
	for _, editor := range vscodeEditors {
		if editor.fork && !forks {
			continue
		}
		if editor.product != "" && config != "" {
			add(filepath.Join(config, editor.product, "User"))
		}
	}
	if home == "" {
		return dirs
	}
	if goos != "darwin" && goos != "windows" {
		if fallback := filepath.Join(home, ".config"); fallback != config {
			// a stale XDG_CONFIG_HOME must not hide the default location
			for _, editor := range vscodeEditors {
				if editor.fork && !forks {
					continue
				}
				if editor.product != "" {
					add(filepath.Join(fallback, editor.product, "User"))
				}
			}
		}
		for _, app := range flatpakVSCode {
			add(filepath.Join(home, ".var", "app", app[0], "config", app[1], "User"))
		}
	}
	for _, editor := range vscodeEditors {
		if editor.fork && !forks {
			continue
		}
		if editor.server != "" {
			add(filepath.Join(home, editor.server, "data", "User"))
		}
	}
	return dirs
}

func (d *discovery) vscodeGlobalStorageRoots(extensionID string) []string {
	var roots []string
	for _, dir := range d.vscodeUserDirs(true) {
		roots = append(roots, filepath.Join(dir, "globalStorage", extensionID))
	}
	return roots
}
