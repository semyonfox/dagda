package ingest

import (
	"strconv"
	"strings"
)

type antigravityModel struct {
	id       string
	provider string
	rank     uint8
}

type antigravityNames map[uint64]antigravityModel

func (names antigravityNames) observe(id uint64, name antigravityModel) {
	if id == 0 || name.id == "" {
		return
	}
	if prev, seen := names[id]; seen && prev.id != name.id {
		// a reused id can no longer identify an unnamed call
		names[id] = antigravityModel{}
		return
	}
	name.rank = 2
	names[id] = name
}

func (names antigravityNames) resolve(id uint64) antigravityModel {
	if name, seen := names[id]; seen {
		if name.rank != 0 {
			return name
		}
	} else if slug := antigravityLegacyModel(id); slug != "" {
		m := antigravityModel{id: slug, rank: 1}
		if strings.HasPrefix(slug, "gemini-") {
			m.provider = "google"
		}
		return m
	}
	return antigravityModel{id: "antigravity-model-" + strconv.FormatUint(id, 10)}
}

// the early ids are Model enum values. Later placeholder ids follow T3 Code's
// observed mappings and only apply if this scan has no recorded name
func antigravityLegacyModel(id uint64) string {
	switch id {
	case 246:
		return "gemini-2.5-pro"
	case 312, 313, 329:
		return "gemini-2.5-flash"
	case 330:
		return "gemini-2.5-flash-lite"
	case 281, 282:
		return "claude-sonnet-4"
	case 290, 291:
		return "claude-opus-4"
	case 333, 334:
		return "claude-sonnet-4-5"
	case 340, 341:
		return "claude-haiku-4-5"
	case 342:
		return "gpt-oss-120b-medium"
	case 1026:
		return "claude-opus-4-6"
	case 1035:
		return "claude-sonnet-4-6"
	case 1402:
		return "claude-opus-5-5"
	case 1016, 1036, 1037:
		return "gemini-3.1-pro"
	case 1018, 1047, 1084:
		return "gemini-3-flash-preview"
	case 1021:
		return "gemini-3.1-flash-image"
	case 1050:
		return "gemini-3.1-flash-lite"
	case 1020, 1132, 1133, 1187:
		return "gemini-3.5-flash"
	case 1071, 1072, 1073, 1196, 1266:
		return "gemini-3.6-flash"
	case 1298, 1299, 1300, 1301:
		return "gemini-3.7-flash"
	case 1318, 1319, 1320, 1322:
		return "gemini-3.8-flash"
	case 1417, 1418, 1419, 1681:
		return "gemini-4-argon"
	case 1427, 1437, 1667:
		return "gemini-4-carbon"
	case 1525, 1526, 1527, 1669:
		return "gemini-4-hydrogen"
	case 1532, 1533, 1537:
		return "gemini-4-neon"
	}
	return ""
}

func antigravityModelFromText(text string) antigravityModel {
	text = strings.TrimSpace(text)
	if text == "" {
		return antigravityModel{}
	}
	base, effort, _ := strings.Cut(strings.ToLower(text), "(")
	slug := strings.ReplaceAll(strings.TrimSpace(base), " ", "-")
	switch {
	case strings.HasPrefix(slug, "gemini-"):
		if slug == "gemini-pro-orchestrator" && effort != "" {
			slug += "-" + strings.Trim(strings.TrimSpace(effort), ")")
		}
		return antigravityModel{id: antigravityGeminiModel(slug), provider: "google", rank: 3}
	case strings.HasPrefix(slug, "claude-"):
		rest := strings.TrimPrefix(slug, "claude-")
		if version, family, ok := strings.Cut(rest, "-"); ok && version != "" && version[0] >= '0' && version[0] <= '9' {
			slug = "claude-" + family + "-" + version
		}
		return antigravityModel{id: strings.ReplaceAll(strings.TrimSuffix(slug, "-thinking"), ".", "-"), rank: 3}
	case strings.HasPrefix(slug, "gpt-"):
		return antigravityModel{id: slug, rank: 3}
	}
	return antigravityModel{id: text, rank: 1}
}

func antigravityGeminiModel(slug string) string {
	switch slug {
	case "gemini-3-flash-agent", "gemini-3-flash-agent-a", "gemini-3-flash-agent-b", "gemini-3-flash-a", "gemini-3-flash-b":
		return "gemini-3.5-flash"
	case "gemini-3.7-flash-safety-le":
		return "gemini-3.7-flash"
	case "gemini-pro-orchestrator-neon":
		return "gemini-4-neon"
	case "gemini-pro-orchestrator-argon", "gemini-pro-orchestrator-g1-pro":
		return "gemini-4-argon"
	case "gemini-pro-orchestrator":
		return "gemini-4-carbon"
	}
	for _, suffix := range [...]string{"-extra-low", "-low", "-medium", "-high", "-tiered", "-control", "-thinking", "-agent", "-orchestrator", "-trial", "-b", "-h", "-n", "-r"} {
		if base, ok := strings.CutSuffix(slug, suffix); ok {
			slug = base
			break
		}
	}
	if slug == "gemini-3-flash" {
		return "gemini-3-flash-preview"
	}
	return slug
}
