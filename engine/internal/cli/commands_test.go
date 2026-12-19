package cli

import (
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/ingest"
)

func TestFocusedCommandHelp(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		want, absent string
	}{
		{[]string{"help"}, "REPORTS", "--subagents"},
		{[]string{"help", "summary"}, "last 30 local calendar days", "dagda price MODEL"},
		{[]string{"daily", "--help"}, "Includes all available history", "last 30 local calendar days"},
		{[]string{"help", "sessions"}, "dagda session [NAME ...] [flags]", "dagda agents [NAME"},
		{[]string{"agents", "--help"}, "--installed", "--group-by"},
		{[]string{"providers", "-h"}, "dagda providers [NAME", "--since"},
		{[]string{"price", "--help"}, "dagda price MODEL", "--agent"},
		{[]string{"price", "fixture-model", "-h"}, "dagda price MODEL", "no rate on file"},
		{[]string{"help", "version"}, "dagda --version", "--all-time"},
	} {
		code, out, err := runCapturedCLI(t, tc.args...)
		if code != 0 || err != "" || !strings.Contains(out, tc.want) || strings.Contains(out, tc.absent) {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", tc.args, code, out, err)
		}
	}
}

func TestCommandValidationBeforeLookupOrScan(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"agents", "--jsno"}, "flag provided but not defined"},
		{[]string{"agents", "claude", "--jsno"}, "flag provided but not defined"},
		{[]string{"agents", "claudee"}, "unknown agent"},
		{[]string{"price", "fixture-model", "--jsno"}, "flag provided but not defined"},
		{[]string{"price"}, "needs a model id"},
		{[]string{"version", "extra"}, "accepts no arguments"},
		{[]string{"help", "unknown"}, "unknown command"},
		{[]string{"help", "daily", "weekly"}, "one command name"},
		{[]string{"summary", "--agent", "claudee"}, "unknown agent"},
		{[]string{"summary", "--agent", "GROKBOT"}, "no measured usage"},
		{[]string{"daily", "extra"}, "unexpected report arguments"},
		{[]string{"daily", "--limit=-1"}, "must not be negative"},
		{[]string{"daily", "--breakdown", "--group-by", "model"}, "one or the other"},
		{[]string{"daily", "--from", "2026-01-01"}, "flag provided but not defined"},
	} {
		code, out, err := runCapturedCLI(t, tc.args...)
		if code != 2 || out != "" || !strings.Contains(err, tc.want) || !strings.Contains(err, "Run `dagda help") {
			t.Fatalf("%v: exit=%d stdout=%q stderr=%q", tc.args, code, out, err)
		}
	}
}

func TestLastZeroIsRejected(t *testing.T) {
	for _, args := range [][]string{{"--last", "0"}, {"--last", "-2"}} {
		_, err := parseReportOptions("daily", args)
		if err == nil || !strings.Contains(err.Error(), "at least 1") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	opts, err := parseReportOptions("daily", []string{"--last", "1"})
	if err != nil || opts.filter.From == "" || opts.filter.To == "" {
		t.Fatalf("last 1: from=%q to=%q err=%v", opts.filter.From, opts.filter.To, err)
	}
}

func TestInterspersedFlagsKeepValuesAndEndMarker(t *testing.T) {
	fs := flag.NewFlagSet("lookup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	noColor := fs.Bool("no-color", false, "")
	agent := fs.String("agent", "", "")
	limit := fs.Int("limit", 0, "")
	args, err := parseFlags(fs, []string{"first", "--no-color", "second", "--agent", "-name", "--limit=-2", "--", "--literal", "-h"})
	if err != nil || !*noColor || *agent != "-name" || *limit != -2 || !reflect.DeepEqual(args, []string{"first", "second", "--literal", "-h"}) {
		t.Fatalf("args=%v noColor=%v agent=%q limit=%d err=%v", args, *noColor, *agent, *limit, err)
	}
}

func TestAgentFiltersPreserveCatalogRows(t *testing.T) {
	rows := []ingest.ProviderInfo{
		{Agent: "claude", Installed: true, Status: "local", Roots: []string{"fixture"}},
		{Agent: "cursor-agent", Installed: true, Status: "local", ExplicitOnly: true},
		{Agent: "grokbot", Status: "source-limited", Coverage: "no measured usage"},
	}
	for _, tc := range []struct {
		names     []string
		installed bool
		want      []ingest.ProviderInfo
	}{
		{nil, false, rows},
		{nil, true, rows[:2]},
		{[]string{"CLAUDE", "GROKBOT"}, false, []ingest.ProviderInfo{rows[0], rows[2]}},
		{[]string{"GROKBOT"}, true, []ingest.ProviderInfo{}},
	} {
		got := filterAgents(rows, tc.names, tc.installed)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("names=%v installed=%v: got %+v want %+v", tc.names, tc.installed, got, tc.want)
		}
	}
}
