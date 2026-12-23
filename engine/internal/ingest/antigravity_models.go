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

func antigravityNumericModel(id uint64) antigravityModel {
	return antigravityModel{id: "antigravity-model-" + strconv.FormatUint(id, 10)}
}

func antigravityModelFromText(text string) antigravityModel {
	text = strings.TrimSpace(text)
	if text == "" {
		return antigravityModel{}
	}
	lower := strings.ToLower(text)
	if canonical, ok := antigravityGeminiModel(lower); ok {
		return antigravityModel{id: canonical, provider: "google", rank: 2}
	}

	if base := strings.TrimSpace(strings.SplitN(lower, "(", 2)[0]); base != "" {
		converted := strings.ReplaceAll(base, " ", "-")
		if strings.HasPrefix(converted, "claude-") || strings.HasPrefix(converted, "gpt-") {
			return antigravityModel{id: converted, rank: 2}
		}
	}
	return antigravityModel{id: text, rank: 1}
}

func antigravityGeminiModel(lower string) (string, bool) {
	if strings.HasPrefix(lower, "gemini-") {
		for _, suffix := range [...]string{"-high", "-medium", "-low"} {
			lower = strings.TrimSuffix(lower, suffix)
		}
		return lower, true
	}

	base := strings.TrimSpace(strings.SplitN(lower, "(", 2)[0])
	parts := strings.Fields(base)
	if len(parts) < 3 || parts[0] != "gemini" || !antigravityVersion(parts[1]) {
		return "", false
	}
	family := parts[2]
	consumed := 3
	if family == "flash" && len(parts) > consumed && parts[consumed] == "lite" {
		family += "-lite"
		consumed++
	}
	if family != "flash" && family != "flash-lite" && family != "pro" {
		return "", false
	}
	for _, suffix := range parts[consumed:] {
		switch suffix {
		case "thinking", "high", "medium", "low":
		default:
			return "", false
		}
	}
	return "gemini-" + parts[1] + "-" + family, true
}

func antigravityVersion(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}
