package report

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// NormalizeRemote turns the spellings of one repository's URL into one key,
// such as github.com/owner/repo for its SSH, HTTPS and token forms. It keeps
// no user name or credential. A local path or an unparsable URL gives ""
func NormalizeRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	var host, path string
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
		switch u.Scheme {
		case "ssh", "git", "http", "https", "git+ssh", "ssh+git":
		default:
			return ""
		}
		host, path = u.Hostname(), u.Path
	} else if at := strings.Index(raw, "@"); at >= 0 && strings.Contains(raw[at:], ":") && !strings.Contains(raw[:at], "/") {
		// scp-like git@host:owner/repo
		rest := raw[at+1:]
		colon := strings.Index(rest, ":")
		host, path = rest[:colon], rest[colon+1:]
	} else {
		return ""
	}
	path = strings.Trim(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host) + "/" + path
}

// originRemote reads the normalised origin URL of the checkout at root, or ""
func originRemote(root string) string {
	local, ok := localProjectPath(root)
	if !ok {
		return ""
	}
	dotGit := filepath.Join(local, ".git")
	gitDir := dotGit
	if info, err := os.Stat(dotGit); err != nil {
		return ""
	} else if info.Mode().IsRegular() {
		if gitDir, ok = gitDirFromFile(dotGit); !ok {
			return ""
		}
	}
	config, ok := readSmallFile(filepath.Join(gitDir, "config"), maxGitConfigBytes)
	if !ok {
		return ""
	}
	return NormalizeRemote(configValue(config, `remote "origin"`, "url"))
}

// configValue finds key in a section of a git config file. It reads the
// plain form git writes for a cloned remote and nothing fancier
func configValue(config, section, key string) string {
	in := false
	for _, line := range strings.Split(config, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = strings.EqualFold(strings.Trim(line, "[] \t"), section)
			continue
		}
		if !in {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(name), key) {
			return strings.Trim(strings.TrimSpace(value), `"`)
		}
	}
	return ""
}

// AttachRemotes records each call's project origin on the call, for an
// export: the other machine has no checkout at this path but may have one of
// the same repository somewhere else
func AttachRemotes(turns []*model.Record, lineage model.ProjectLineage) {
	catalog := newProjectCatalog(turns, lineage)
	remotes := map[string]string{}
	var previous, updated *model.Attributes
	for i := range turns {
		if turns[i].ProjectRemote != "" {
			continue
		}
		key := catalog.at(i).key
		remote, ok := remotes[key]
		if !ok {
			remote = originRemote(key)
			remotes[key] = remote
		}
		if remote == "" {
			continue
		}
		if previous != turns[i].Attributes || updated.ProjectRemote != remote {
			previous = turns[i].Attributes
			updated = new(*previous)
			updated.ProjectRemote = remote
		}
		turns[i].Attributes = updated
	}
}
