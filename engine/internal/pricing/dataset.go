package pricing

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
)

// a report uses a handful of the thousands of prices in a dataset
// the bundle and verified downloads are sorted. Other files need an index
type dataset struct {
	updated    Date
	schedules  map[string]Schedule
	aliases    map[string]string
	models     map[string]string // the JSON each model is written as
	byProvider map[string]string // keyed with writtenSep

	sorted  struct{ models, byProvider, aliases string }
	mu      sync.Mutex
	decoded map[string]*Model
}

// writtenSep is providerSep as JSON spells it.
const writtenSep = `\u0000`

var errDataset = errors.New("not a pricing dataset")

func indexDataset(raw string) (*dataset, error) { return indexLayout(raw, raw == dataJSON) }

func indexLayout(raw string, ordered bool) (*dataset, error) {
	d := &dataset{decoded: map[string]*Model{}}
	if ordered {
		// pricing-sync uses MarshalIndent, which sorts map keys
		header, body, hasModels := strings.Cut(raw, ",\n  \"models\": {")
		models, body, hasProviders := cutSection(body, "},\n  \"by_provider\": {", byProviderMember)
		byProvider, aliases, hasAliases := cutSection(body, "},\n  \"aliases\": {", aliasMember)
		if hasModels && hasProviders && hasAliases {
			d.sorted.models, d.sorted.byProvider, d.sorted.aliases = models, byProvider, aliases
			d.aliases = make(map[string]string)
			raw = header + "}"
		}
	}
	schema := 0
	var pending sync.WaitGroup
	var indexErr error
	end, err := eachMember(raw, 0, func(key, value string) error {
		switch key {
		case "schema":
			return json.Unmarshal([]byte(value), &schema)
		case "updated":
			return json.Unmarshal([]byte(value), &d.updated)
		case "schedules":
			return json.Unmarshal([]byte(value), &d.schedules)
		case "aliases":
			d.aliases = make(map[string]string, len(value)/64)
			_, err := eachMember(value, 0, func(from, to string) error {
				if to[0] != '"' {
					return errDataset
				}
				from, err := unquote(from)
				if err != nil {
					return err
				}
				d.aliases[from], err = unquote(to[1 : len(to)-1])
				return err
			})
			return err
		case "models", "by_provider":
			// index each table while reading the next section. A repeated
			// key still replaces the earlier table in file order
			pending.Wait()
			if indexErr != nil {
				return indexErr
			}
			table := &d.models
			if key == "by_provider" {
				table = &d.byProvider
			}
			pending.Go(func() { indexErr = indexModels(table, value) })
		}
		return nil
	})
	pending.Wait()
	if indexErr != nil {
		return nil, indexErr
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw[end:]) != "" || schema != SchemaVersion || d.updated.IsZero() || (len(d.models) == 0 && d.sorted.models == "") {
		return nil, errDataset
	}
	return d, nil
}

func indexModels(into *map[string]string, value string) error {
	models := make(map[string]string, len(value)/400)
	*into = models
	_, err := eachMember(value, 0, func(key, value string) error {
		if value[0] != '{' {
			return errDataset
		}
		// every provider key has this one escape, so it's left in the index
		if at := strings.IndexByte(key, '\\'); at >= 0 && !simpleProviderKey(key[at:]) {
			var err error
			if key, err = unquote(key); err != nil {
				return err
			}
			key = strings.ReplaceAll(key, providerSep, writtenSep)
		}
		models[key] = value
		return nil
	})
	return err
}

func simpleProviderKey(escape string) bool {
	return strings.HasPrefix(escape, writtenSep) && strings.IndexByte(escape[len(writtenSep):], '\\') < 0
}

type memberKind int

const (
	modelMember memberKind = iota
	byProviderMember
	aliasMember
)

// firstMember says which section the next whole member of s belongs to.
func firstMember(s string) memberKind {
	_, line, _ := strings.Cut(s, "\n    \"")
	line, _, _ = strings.Cut(line, "\n")
	switch {
	case !strings.HasSuffix(line, "{"):
		return aliasMember
	case strings.Contains(line, writtenSep):
		return byProviderMember
	}
	return modelMember
}

// cutSection is strings.Cut at the heading before the members of a kind. The
// file runs to megabytes, so this jumps to the heading rather than read up to it.
func cutSection(s, heading string, kind memberKind) (before, after string, found bool) {
	at := sort.Search(len(s), func(i int) bool { return firstMember(s[i:]) >= kind })
	before, after, found = strings.Cut(s[at:], heading)
	return s[:at+len(before)], after, found
}

// search by byte offset. each probe advances to the next key at this depth,
// skipping the model's rates and any strings in them
func sortedValue(section, key string) string {
	const member = "\n    \""
	lo, hi := 0, len(section)
	for lo < hi {
		mid := lo + (hi-lo)/2
		n := strings.Index(section[mid:], member)
		if n < 0 || mid+n >= hi {
			hi = mid
			continue
		}
		start := mid + n + len(member)
		end := skipString(section, start-1)
		if end < 0 {
			return ""
		}
		k, err := unquote(section[start : end-1])
		if err != nil {
			return ""
		}
		switch {
		case k < key:
			lo = start
		case k > key:
			hi = mid
		default:
			at := skipSpace(section, end+1)
			if stop := skipValue(section, at); stop > at {
				return section[at:stop]
			}
			return ""
		}
	}
	return ""
}

func (d *dataset) alias(id string) (string, bool) {
	if d.sorted.aliases == "" {
		to, ok := d.aliases[id]
		return to, ok
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	to, ok := d.aliases[id]
	if !ok {
		if v := sortedValue(d.sorted.aliases, id); len(v) > 1 {
			to, _ = unquote(v[1 : len(v)-1])
		}
		d.aliases[id] = to
	}
	return to, to != ""
}

func (d *dataset) model(id string) (*Model, bool) {
	if d == nil {
		return nil, false
	}
	return d.decode(id, d.models[id], d.sorted.models)
}

func (d *dataset) decode(key, raw, sorted string) (*Model, bool) {
	if raw == "" && sorted == "" {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m, ok := d.decoded[key]
	if !ok {
		if sorted != "" {
			raw = sortedValue(sorted, strings.ReplaceAll(key, writtenSep, providerSep))
			if raw == "" {
				d.decoded[key] = nil
				return nil, false
			}
		}
		m = &Model{}
		if json.Unmarshal([]byte(raw), m) != nil || !validModel(m) {
			m = nil
		} else {
			if !strings.Contains(key, writtenSep) {
				m.ID = key
			}
			sortRates(m)
		}
		d.decoded[key] = m
	}
	return m, m != nil
}

// eachMember visits the members of the JSON object at i and returns the index
// after it. Both keys and values are passed as they're written, bar the quotes
// around a key.
func eachMember(s string, i int, visit func(key, value string) error) (int, error) {
	i = skipSpace(s, i)
	if i >= len(s) || s[i] != '{' {
		return 0, errDataset
	}
	if i = skipSpace(s, i+1); i < len(s) && s[i] == '}' {
		return i + 1, nil
	}
	for {
		i = skipSpace(s, i)
		end := skipString(s, i)
		if end < 0 {
			return 0, errDataset
		}
		key := s[i+1 : end-1]
		if i = skipSpace(s, end); i >= len(s) || s[i] != ':' {
			return 0, errDataset
		}
		i = skipSpace(s, i+1)
		if end = skipValue(s, i); end <= i {
			return 0, errDataset
		}
		if err := visit(key, s[i:end]); err != nil {
			return 0, err
		}
		if i = skipSpace(s, end); i >= len(s) {
			return 0, errDataset
		}
		switch s[i] {
		case ',':
			i++
		case '}':
			return i + 1, nil
		default:
			return 0, errDataset
		}
	}
}

func unquote(s string) (string, error) {
	if strings.IndexByte(s, '\\') < 0 {
		return s, nil
	}
	var out string
	err := json.Unmarshal([]byte(`"`+s+`"`), &out)
	return out, err
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\n' || s[i] == '\t' || s[i] == '\r') {
		i++
	}
	return i
}

func skipString(s string, i int) int {
	if i >= len(s) || s[i] != '"' {
		return -1
	}
	// a backslash before the first quote means we need to follow escapes
	if n := strings.IndexByte(s[i+1:], '"'); n >= 0 && s[i+n] != '\\' {
		return i + n + 2
	}
	for i++; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

func skipValue(s string, i int) int {
	// in an indented file an object ends at the first line that closes it at
	// its own depth, as a string can't hold a line break
	if strings.HasPrefix(s[min(i, len(s)):], "{\n") {
		line := strings.LastIndexByte(s[:i], '\n') + 1
		// include the newline to compare the whole indentation
		start := s[max(0, line-1):skipSpace(s, line)]
		if line == 0 {
			start = "\n" + start
		}

		for at := i; ; {
			n := strings.IndexByte(s[at:], '}')
			if n < 0 {
				break // a download can mix compact and indented objects
			}
			if at += n + 1; strings.HasSuffix(s[i:at-1], start) {
				return at
			}
		}
	}
	depth := 0
	for i < len(s) {
		switch s[i] {
		case '"':
			if i = skipString(s, i); i < 0 || depth == 0 {
				return i
			}
			continue
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i
			}
			if depth--; depth == 0 {
				return i + 1
			}
		case ',', ' ', '\n', '\r', '\t':
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}
