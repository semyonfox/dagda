package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

// newest first. An unknown client version gets the newest, as the spec asks
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type rpcRequest struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
	args        func(map[string]any) ([]string, error)
	// trim caps long JSON arrays, since an agent's context is not a pipe
	trim bool
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError"`
}

func cmdMCP(args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		printHelp("mcp")
		return 0
	}
	if len(args) != 0 {
		return commandError("mcp", fmt.Errorf("mcp accepts no arguments"))
	}
	self, err := os.Executable()
	if err != nil {
		return failed(err)
	}
	if err := serveMCP(context.Background(), os.Stdin, os.Stdout, runSelf(self)); err != nil {
		return failed(err)
	}
	return 0
}

// runner runs one dagda command and returns its stdout, stderr and whether
// it succeeded. Each call is a fresh process, so one call's flags such as
// --timezone can't leak into the next and the output is exactly the CLI's
type runner func(ctx context.Context, args []string) (stdout, stderr []byte, ok bool)

func runSelf(self string) runner {
	return func(ctx context.Context, args []string) ([]byte, []byte, bool) {
		var out, errOut bytes.Buffer
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Stdout, cmd.Stderr = &out, &errOut
		cmd.Env = append(os.Environ(), "NO_COLOR=1")
		err := cmd.Run()
		return out.Bytes(), errOut.Bytes(), err == nil
	}
}

// serveMCP speaks MCP over newline-delimited JSON-RPC until in closes
func serveMCP(ctx context.Context, in io.Reader, out io.Writer, run runner) error {
	r := bufio.NewReader(in)
	enc := json.NewEncoder(out)
	tools := mcpTools()
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			if resp, ok := handleMCP(ctx, line, tools, run); ok {
				if err := enc.Encode(resp); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func handleMCP(ctx context.Context, line []byte, tools []mcpTool, run runner) (rpcResponse, bool) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}, true
	}
	// notifications, such as notifications/initialized, get no reply
	if len(req.ID) == 0 {
		return rpcResponse{}, false
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		v := mcpVersions[0]
		if slices.Contains(mcpVersions, p.ProtocolVersion) {
			v = p.ProtocolVersion
		}
		resp.Result = map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "dagda", "version": version()},
			"instructions": "Dagda reads AI coding agents' local logs and prices them at API list rates. " +
				"Dollar figures are list value, not a bill: subscription usage is covered by a flat plan. " +
				"Unknown models stay unpriced rather than guessed.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": tools}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{-32602, "invalid params"}
			break
		}
		i := slices.IndexFunc(tools, func(t mcpTool) bool { return t.Name == p.Name })
		if i < 0 {
			resp.Error = &rpcError{-32602, "unknown tool " + strconv.Quote(p.Name)}
			break
		}
		resp.Result = callTool(ctx, tools[i], p.Arguments, run)
	default:
		resp.Error = &rpcError{-32601, "method not found: " + req.Method}
	}
	return resp, true
}

func callTool(ctx context.Context, tool mcpTool, arguments map[string]any, run runner) mcpCallResult {
	fail := func(text string) mcpCallResult {
		return mcpCallResult{Content: []mcpContent{{Type: "text", Text: text}}, IsError: true}
	}
	args, err := tool.args(arguments)
	if err != nil {
		return fail(err.Error())
	}
	stdout, stderr, ok := run(ctx, args)
	// failures explain themselves on stderr. Output with nothing there is still
	// an answer: price exits 1 when any one model has no rate
	if !ok && (len(stdout) == 0 || len(stderr) > 0) {
		return fail(cmp.Or(strings.TrimSpace(string(stderr)), "dagda failed without a message"))
	}
	text := string(stdout)
	if tool.trim {
		limit := 25
		if n, ok := arguments["limit"].(float64); ok {
			limit = int(n)
		}
		text = trimJSON(stdout, limit)
	}
	content := []mcpContent{{Type: "text", Text: text}}
	if warn := strings.TrimSpace(string(stderr)); warn != "" {
		content = append(content, mcpContent{Type: "text", Text: warn})
	}
	return mcpCallResult{Content: content}
}

// trimJSON keeps the first limit rows of each list, or the last for the time
// series, which ends today, and says how long each list really was
func trimJSON(raw []byte, limit int) string {
	var doc map[string]any
	if limit <= 0 || json.Unmarshal(raw, &doc) != nil {
		return string(raw)
	}
	cut := map[string]int{}
	for key, v := range doc {
		list, ok := v.([]any)
		// group_by describes the levels of every row, even when only one row fits
		if !ok || key == "group_by" || len(list) <= limit {
			continue
		}
		cut[key] = len(list)
		if key == "series" || (key == "rows" && isTimeline(doc["command"])) {
			doc[key] = list[len(list)-limit:]
		} else {
			doc[key] = list[:limit]
		}
	}
	if len(cut) == 0 {
		return string(raw)
	}
	doc["truncated_lists"] = cut
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(out)
}

func isTimeline(cmd any) bool {
	s, _ := cmd.(string)
	return s == "hourly" || s == "daily" || s == "weekly" || s == "monthly"
}

var (
	filterProps = map[string]any{
		"since":     map[string]any{"type": "string", "description": "first day, YYYY-MM-DD"},
		"until":     map[string]any{"type": "string", "description": "last day, YYYY-MM-DD"},
		"last":      map[string]any{"type": "integer", "minimum": 1, "description": "the current period and the ones before it: weeks for weekly, months for monthly, days otherwise"},
		"all_time":  map[string]any{"type": "boolean", "description": "all history; the summary otherwise covers 30 days"},
		"agents":    stringArray("agent ids, as list_agents gives them"),
		"models":    stringArray("model ids; a substring or near spelling also matches"),
		"projects":  stringArray("project paths, folder names or labels"),
		"sessions":  stringArray("session ids or id prefixes"),
		"subagents": map[string]any{"type": "string", "enum": []string{"include", "only", "exclude"}},
		"timezone":  map[string]any{"type": "string", "description": "IANA zone for days and hours, e.g. Europe/Dublin"},
		"limit":     map[string]any{"type": "integer", "minimum": 0, "description": "rows per list; 0 for all"},
	}
	readOnly = map[string]any{"readOnlyHint": true, "openWorldHint": false}
)

func stringArray(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func schema(extra map[string]any, required ...string) map[string]any {
	props := map[string]any{}
	for k, v := range filterProps {
		props[k] = v
	}
	for k, v := range extra {
		props[k] = v
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var reportKinds = []string{"summary", "hourly", "daily", "weekly", "monthly", "session", "model", "project"}

func mcpTools() []mcpTool {
	dims := []string{"hour", "day", "week", "month", "agent", "model", "provider", "project", "branch", "session"}
	return []mcpTool{
		{
			Name:  "usage_report",
			Title: "Usage report",
			Description: "Tokens and API list value of AI coding agent usage on this machine, as one report: " +
				"summary (totals, daily series, top models, agents, projects), a timeline (hourly, daily, weekly, monthly), " +
				"or per session, model or project. Same JSON as `dagda REPORT --json`, with long lists capped by limit (default 25).",
			InputSchema: schema(map[string]any{
				"report":   map[string]any{"type": "string", "enum": reportKinds, "description": "which report; default summary"},
				"group_by": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": dims}, "description": "nest rows by these, in order"},
			}),
			Annotations: readOnly,
			trim:        true,
			args: func(a map[string]any) ([]string, error) {
				kind := "summary"
				if v, ok := a["report"]; ok {
					s, ok := v.(string)
					if !ok || !slices.Contains(reportKinds, s) {
						return nil, fmt.Errorf("report must be one of %s", strings.Join(reportKinds, ", "))
					}
					kind = s
				}
				args, err := filterArgs(a, "report", "group_by", "limit")
				if err != nil {
					return nil, err
				}
				if v, ok := a["group_by"]; ok {
					list, err := stringArg(v, "group_by")
					if err != nil {
						return nil, err
					}
					args = append(args, "--group-by", strings.Join(list, ","))
				}
				return append([]string{kind, "--json", "--plain", "--limit", "0"}, args...), nil
			},
		},
		{
			Name:  "expensive_calls",
			Title: "Expensive calls and cache misses",
			Description: "Single calls ranked by API list cost, and cache misses: calls that sent most of the previous prompt again " +
				"instead of reading it from cache, with the extra cost and the idle gap before them. " +
				"Same JSON as `dagda turns --json`.",
			InputSchema: schema(nil),
			Annotations: readOnly,
			args: func(a map[string]any) ([]string, error) {
				args, err := filterArgs(a)
				if err != nil {
					return nil, err
				}
				return append([]string{"turns", "--json", "--plain"}, args...), nil
			},
		},
		{
			Name:        "list_agents",
			Title:       "Agents",
			Description: "The coding agents dagda can read, and where it found their logs on this machine.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"installed": map[string]any{"type": "boolean", "description": "only agents with logs found here"},
			}, "additionalProperties": false},
			Annotations: readOnly,
			args: func(a map[string]any) ([]string, error) {
				args := []string{"agents", "--json"}
				for k, v := range a {
					if k != "installed" {
						return nil, fmt.Errorf("unknown argument %q", k)
					}
					b, ok := v.(bool)
					if !ok {
						return nil, fmt.Errorf("installed must be a boolean")
					}
					if b {
						args = append(args, "--installed")
					}
				}
				return args, nil
			},
		},
		{
			Name:        "model_price",
			Title:       "Model prices",
			Description: "API list rates per million tokens for models, with the dates each rate took effect.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"models": stringArray("model ids"),
			}, "required": []string{"models"}, "additionalProperties": false},
			Annotations: readOnly,
			args: func(a map[string]any) ([]string, error) {
				for k := range a {
					if k != "models" {
						return nil, fmt.Errorf("unknown argument %q", k)
					}
				}
				models, err := stringArg(a["models"], "models")
				if err != nil || len(models) == 0 {
					return nil, fmt.Errorf("models must be a non-empty list of model ids")
				}
				return append(append([]string{"price", "--no-color"}, "--"), models...), nil
			},
		},
	}
}

// filterArgs turns the shared filter arguments into flags. A name that is
// neither a filter nor in skip is an error, so a misspelt filter can't widen
// a report
func filterArgs(a map[string]any, skip ...string) ([]string, error) {
	var args []string
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if slices.Contains(skip, k) {
			continue
		}
		v := a[k]
		switch k {
		case "since", "until", "subagents", "timezone":
			s, ok := v.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("%s must be a non-empty string", k)
			}
			args = append(args, "--"+k, s)
		case "last", "limit":
			n, ok := v.(float64)
			if !ok || n != float64(int(n)) {
				return nil, fmt.Errorf("%s must be a whole number", k)
			}
			args = append(args, "--"+k, strconv.Itoa(int(n)))
		case "all_time":
			b, ok := v.(bool)
			if !ok {
				return nil, fmt.Errorf("all_time must be a boolean")
			}
			if b {
				args = append(args, "--all-time")
			}
		case "agents", "models", "projects", "sessions":
			list, err := stringArg(v, k)
			if err != nil {
				return nil, err
			}
			for _, item := range list {
				args = append(args, "--"+strings.TrimSuffix(k, "s"), item)
			}
		default:
			return nil, fmt.Errorf("unknown argument %q", k)
		}
	}
	return args, nil
}

func stringArg(v any, name string) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of strings", name)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, ok := item.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("%s must be a list of non-empty strings", name)
		}
		out = append(out, s)
	}
	return out, nil
}
