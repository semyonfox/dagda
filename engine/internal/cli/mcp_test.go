package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestMCPSession(t *testing.T) {
	var calls [][]string
	run := func(_ context.Context, args []string) ([]byte, []byte, bool) {
		calls = append(calls, args)
		if args[0] == "daily" {
			return []byte(`{"command":"daily","group_by":["project","branch","model"],"rows":[{"key":"2026-09-01"},{"key":"2026-09-02"},{"key":"2026-09-03"}],"totals":{"cost":3}}`), []byte("dagda: warning: one bad file\n"), true
		}
		return nil, []byte("dagda: unknown agent \"claudee\"\n"), false
	}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2099-01-01"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_report","arguments":{"report":"daily","agents":["claude","codex"],"last":7,"limit":2,"group_by":["project","branch","model"]}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"usage_report","arguments":{"agent":"claude"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"expensive_calls","arguments":{"agents":["claudee"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"resources/list"}`,
		`not json`,
	}, "\n")
	var out bytes.Buffer
	if err := serveMCP(context.Background(), strings.NewReader(in), &out, run); err != nil {
		t.Fatal(err)
	}
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("reply %q: %v", line, err)
		}
		replies = append(replies, m)
	}
	// the notification gets no reply, everything else one each
	if len(replies) != 6 {
		t.Fatalf("replies = %s", out.String())
	}
	if v := replies[0]["result"].(map[string]any)["protocolVersion"]; v != mcpVersions[0] {
		t.Errorf("an unknown client version should get the newest, got %v", v)
	}

	if len(calls) != 2 || !slices.Equal(calls[0], []string{"daily", "--json", "--plain", "--limit", "0", "--agent", "claude", "--agent", "codex", "--last", "7", "--group-by", "project,branch,model"}) {
		t.Fatalf("command lines = %q", calls)
	}
	report := replies[1]["result"].(map[string]any)
	content := report["content"].([]any)
	var doc struct {
		GroupBy   []string               `json:"group_by"`
		Rows      []struct{ Key string } `json:"rows"`
		Truncated map[string]int         `json:"truncated_lists"`
	}
	if err := json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &doc); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(doc.GroupBy, []string{"project", "branch", "model"}) || doc.Truncated["group_by"] != 0 {
		t.Errorf("report lost its grouping = %+v", doc)
	}
	// a timeline keeps its latest rows
	if len(doc.Rows) != 2 || doc.Rows[0].Key != "2026-09-02" || doc.Truncated["rows"] != 3 {
		t.Errorf("trimmed report = %+v", doc)
	}
	if len(content) != 2 || !strings.Contains(content[1].(map[string]any)["text"].(string), "one bad file") {
		t.Errorf("warnings should follow the report: %v", content)
	}

	for id, want := range map[int]string{2: `unknown argument \"agent\"`, 3: `unknown agent \"claudee\"`} {
		r := replies[id]["result"].(map[string]any)
		if r["isError"] != true || !strings.Contains(strings.ReplaceAll(mustJSON(t, r), `\\`, `\`), want) {
			t.Errorf("call %d = %v, want an error with %s", id+1, r, want)
		}
	}
	if replies[4]["error"].(map[string]any)["code"] != float64(-32601) || replies[5]["error"].(map[string]any)["code"] != float64(-32700) {
		t.Errorf("errors = %v %v", replies[4], replies[5])
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
