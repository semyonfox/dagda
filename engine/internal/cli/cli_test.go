package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/report"
)

func TestDefaultDimensions(t *testing.T) {
	model := []report.Dimension{report.DimModel}
	for _, tc := range []struct {
		name      string
		cmd       string
		spec      string
		breakdown bool
		dims      []report.Dimension
		want      []report.Dimension
	}{
		{name: "daily defaults to model", cmd: "daily", want: model},
		{name: "session defaults to model", cmd: "session", want: model},
		{name: "project stays flat", cmd: "project", want: nil},
		{name: "project explicit model", cmd: "project", spec: "model", dims: model, want: model},
		{name: "project breakdown", cmd: "project", breakdown: true, want: model},
		{name: "explicit flat remains flat", cmd: "daily", spec: "none", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := defaultDimensions(tc.cmd, tc.spec, tc.breakdown, tc.dims)
			if len(got) != len(tc.want) {
				t.Fatalf("dimensions = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("dimensions = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestLimitDefaultsPerCommand(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		args []string
		want int
	}{
		{"summary", nil, 7},
		{"summary", []string{"--limit", "0"}, 0},
		{"summary", []string{"--limit", "3"}, 3},
		{"daily", nil, 0},
		{"daily", []string{"--limit", "3"}, 3},
	} {
		opts, err := parseReportOptions(tc.cmd, tc.args)
		if err != nil || opts.limit != tc.want {
			t.Errorf("%s %v: limit=%d err=%v, want %d", tc.cmd, tc.args, opts.limit, err, tc.want)
		}
	}
}

func TestProjectFilterWarnsOnLooseAndMissedNames(t *testing.T) {
	isolatedMachine(t, `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","requestId":"r1","sessionId":"s1","cwd":"/proj","message":{"id":"m1","model":"claude-sonnet-4-5","usage":{"input_tokens":1,"output_tokens":1}}}`)
	for _, tc := range []struct {
		query      string
		turns      int
		warning    string
		exactQuiet bool
	}{
		{query: "proj", turns: 1, exactQuiet: true},
		{query: "pro", turns: 1, warning: `project "pro" matched proj`},
		{query: "zzzz", turns: 0, warning: `no project matches "zzzz"`},
	} {
		t.Run(tc.query, func(t *testing.T) {
			code, stdout, stderr := runCapturedCLI(t, "project", "-a", tc.query, "--json")
			if code != 0 {
				t.Fatalf("exit=%d stderr=%s", code, stderr)
			}
			var rep report.Report
			if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.MatchedTurns != tc.turns {
				t.Fatalf("matched %d turns, want %d\nstderr=%s", rep.MatchedTurns, tc.turns, stderr)
			}
			if tc.exactQuiet {
				if strings.Contains(stderr, "matched") || strings.Contains(stderr, "no project matches") {
					t.Fatalf("exact project filter warned: %s", stderr)
				}
				return
			}
			if !strings.Contains(stderr, tc.warning) {
				t.Fatalf("stderr = %q, want %q", stderr, tc.warning)
			}
		})
	}
}
