package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// t3Base is T3 Code's state dir, which T3 itself reads from T3CODE_HOME.
func t3Base(home string) string {
	if base := strings.TrimSpace(os.Getenv("T3CODE_HOME")); base != "" {
		return base
	}
	return filepath.Join(home, ".t3")
}

type t3Instance struct {
	Driver string `json:"driver"`
	Config struct {
		LaunchArgs string `json:"launchArgs"`
		HomePath   string `json:"homePath"`
		SetupMode  string `json:"setupMode"`
	} `json:"config"`
	Environment []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"environment"`
}

// env returns the instance's own value for a variable. T3 lets the last
// definition win and matches names case-insensitively on windows.
func (i t3Instance) env(name string) string {
	return strings.TrimSpace(i.rawEnv(name))
}

func (i t3Instance) rawEnv(name string) string {
	value := ""
	for _, variable := range i.Environment {
		if variable.Name == name || runtime.GOOS == "windows" && strings.EqualFold(variable.Name, name) {
			value = variable.Value
		}
	}
	return value
}

func (d *discovery) t3Homes(home, driver string) []string {
	if d.t3 != nil {
		return d.t3[driver]
	}
	d.t3 = make(map[string][]string)
	settingsPath := filepath.Join(t3Base(home), "userdata", "settings.json")
	if info, err := os.Stat(settingsPath); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	data, err := os.ReadFile(settingsPath)
	var settings struct {
		ProviderInstances map[string]t3Instance `json:"providerInstances"`
	}
	if err != nil || json.Unmarshal(data, &settings) != nil {
		return nil
	}
	for _, instance := range settings.ProviderInstances {
		dir := strings.TrimSpace(instance.Config.HomePath)
		switch instance.Driver {
		case "claudeAgent":
			if dir == "" {
				dir = instance.env("CLAUDE_CONFIG_DIR")
			}
		case "pi":
			homeKey := "HOME"
			if runtime.GOOS == "windows" {
				homeKey = "USERPROFILE"
			}
			launchHome := instance.rawEnv(homeKey)
			if launchHome == "" {
				launchHome = home
			}
			if dir := expandHome(piLaunchDir(instance.Config.LaunchArgs), launchHome); filepath.IsAbs(dir) {
				d.t3["pi"] = append(d.t3["pi"], existingDir(dir))
			}
			d.t3["pi"] = append(d.t3["pi"], piSessions(launchHome, instance.rawEnv("PI_CODING_AGENT_DIR"), instance.rawEnv("PI_CODING_AGENT_SESSION_DIR")))
			continue
		case "githubCopilot":
			dir = instance.env("COPILOT_HOME")
			if dir == "" {
				homeName := "HOME"
				if runtime.GOOS == "windows" {
					homeName = "USERPROFILE"
				}
				if root := instance.env(homeName); filepath.IsAbs(root) {
					dir = filepath.Join(root, ".copilot")
				}
			}
		case "opencode":
			d.t3["opencode"] = append(d.t3["opencode"], openCodeDirs(home, instance.env("OPENCODE_DATA_DIR"), instance.env("XDG_DATA_HOME"))...)
			continue
		case "codex":
			if dir == "" && instance.Config.SetupMode != "managed" {
				dir = instance.env("CODEX_HOME")
			}
		default:
			continue
		}
		if dir != "" {
			d.t3[instance.Driver] = append(d.t3[instance.Driver], expandHome(dir, home))
		}
	}
	for _, homes := range d.t3 {
		slices.Sort(homes)
	}
	return d.t3[driver]
}

func expandHome(dir, home string) string {
	if dir == "~" || strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
		return filepath.Join(home, strings.TrimLeft(strings.TrimPrefix(dir, "~"), `/\`))
	}
	return dir
}

// T3 can move just the sessions it launches. A quoted prompt may contain
// the flag too, so read whole arguments without evaluating a shell
func piLaunchDir(args string) string {
	if !strings.Contains(args, "--session-dir") {
		return ""
	}
	var dir string
	value := false
	for args != "" {
		args = strings.TrimLeft(args, shellSpace)
		if args == "" {
			break
		}
		var word strings.Builder
		var quote byte
		for len(args) > 0 {
			c := args[0]
			args = args[1:]
			switch {
			case quote == 0 && strings.IndexByte(shellSpace, c) >= 0:
				goto end
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && (c == '\'' || c == '"'):
				quote = c
			case c == '\\' && len(args) > 0 && (quote == 0 && strings.IndexByte(shellSpace+"'\"", args[0]) >= 0 || quote == '"' && strings.IndexByte("\"\\$`", args[0]) >= 0):
				word.WriteByte(args[0])
				args = args[1:]
			default:
				word.WriteByte(c)
			}
		}
	end:
		arg := word.String()
		if value {
			dir = arg
			value = false
		} else if arg == "--session-dir" {
			value = true
		} else if path, ok := strings.CutPrefix(arg, "--session-dir="); ok {
			dir = path
		}
	}
	return dir
}
