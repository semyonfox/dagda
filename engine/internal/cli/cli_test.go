package cli

import (
	"strings"
	"testing"
	"time"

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

func TestLastCountsWholePeriods(t *testing.T) {
	// a Monday mid-month, so each period starts somewhere different
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		cmd  string
		n    int
		want string
	}{
		{"daily", 1, "2026-12-14"},
		{"hourly", 7, "2026-12-08"},
		{"weekly", 1, "2026-12-14"},
		{"weekly", 2, "2026-12-07"},
		{"monthly", 3, "2026-10-01"},
		{"monthly", 13, "2025-12-01"},
	} {
		if got := lastPeriods(tc.cmd, tc.n, now); got != tc.want {
			t.Errorf("%s --last %d starts %s, want %s", tc.cmd, tc.n, got, tc.want)
		}
	}
}

func TestTimezoneLastsOneParse(t *testing.T) {
	t.Cleanup(func() { time.Local = systemZone })
	if _, err := parseReportOptions("daily", []string{"--timezone", "Asia/Tokyo"}); err != nil {
		t.Fatal(err)
	}
	if time.Local.String() != "Asia/Tokyo" {
		t.Fatalf("zone = %s", time.Local)
	}
	// the MCP server parses many requests in one process
	if _, err := parseReportOptions("daily", nil); err != nil {
		t.Fatal(err)
	}
	if time.Local != systemZone {
		t.Fatalf("zone stayed %s after a parse without --timezone", time.Local)
	}
}

func TestLooseProjectFilterSaysWhatItMatched(t *testing.T) {
	isolatedMachine(t, `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","requestId":"r1","sessionId":"s1","cwd":"/proj","message":{"id":"m1","model":"claude-sonnet-4-5","usage":{"input_tokens":1,"output_tokens":1}}}`)
	for query, warns := range map[string]bool{"proj": false, "pro": true} {
		code, _, stderr := runCapturedCLI(t, "project", "-a", query, "--json")
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", query, code, stderr)
		}
		if got := strings.Contains(stderr, `project "`+query+`" matched proj`); got != warns {
			t.Errorf("%s: warned = %v, want %v: %s", query, got, warns, stderr)
		}
	}
}
