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
		HomePath  string `json:"homePath"`
		SetupMode string `json:"setupMode"`
	} `json:"config"`
	Environment []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"environment"`
}

// env returns the instance's own value for a variable. T3 lets the last
// definition win and matches names case-insensitively on windows.
func (i t3Instance) env(name string) string {
	value := ""
	for _, variable := range i.Environment {
		if variable.Name == name || runtime.GOOS == "windows" && strings.EqualFold(variable.Name, name) {
			value = strings.TrimSpace(variable.Value)
		}
	}
	return value
}

func (d *discovery) t3Homes(home, driver string) []string {
	if d.t3 != nil {
		return d.t3[driver]
	}
	d.t3 = make(map[string][]string)
	data, err := os.ReadFile(filepath.Join(t3Base(home), "userdata", "settings.json"))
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
