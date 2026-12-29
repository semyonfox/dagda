package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/plans"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func TestPaymentReportDatesFiltersJSONAndTerminal(t *testing.T) {
	stamp := time.Date(2026, 10, 8, 0, 15, 0, 0, time.Local).Format(time.RFC3339)
	isolatedMachine(t, fmt.Sprintf(`{"type":"assistant","timestamp":%q,"requestId":"r1","sessionId":"fixture","message":{"id":"m1","model":"claude-sonnet-4-5","usage":{"input_tokens":1000000}}}`, stamp))
	dir := filepath.Join(os.Getenv("HOME"), ".dagda")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DAGDA_PLANS_FILE", "")
	t.Setenv("CODEX_HOME", filepath.Join(dir, "missing-codex"))
	body := `{
		"subscriptions":[{"agent":"claude","name":"Example plan","monthly_usd":31}],
		"payments":[
			{"id":"old","provider":"Example A","agent":"claude","date":"2025-01-01","currency":"EUR","amount_minor":1000},
			{"id":"new","provider":"Example A","agent":"claude","date":"2026-10-08","currency":"EUR","amount_minor":2300},
			{"id":"api","provider":"Example A","date":"2026-10-08","currency":"USD","amount_minor":700},
			{"id":"refund","provider":"Example B","agent":"codex","date":"2026-10-09","currency":"GBP","amount_minor":-5}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plans.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	all := []plans.PaymentCurrencyTotal{
		{Currency: "EUR", AmountMinor: 3300, Payments: 2},
		{Currency: "GBP", AmountMinor: -5, Payments: 1},
		{Currency: "USD", AmountMinor: 700, Payments: 1},
	}
	for _, tc := range []struct {
		name string
		args []string
		want []plans.PaymentCurrencyTotal
	}{
		{"summary all time", []string{"-a"}, all},
		{"daily all time", []string{"daily", "-a"}, all},
		{"inclusive local dates", []string{"--since", "2026-10-08", "--until", "2026-10-08"},
			[]plans.PaymentCurrencyTotal{{Currency: "EUR", AmountMinor: 2300, Payments: 1}, all[2]}},
		{"explicit agent", []string{"-a", "--agent", "claude"}, all[:1]},
		{"model filter", []string{"-a", "--model", "claude-sonnet-4-5"}, nil},
		{"project filter", []string{"project", "-a", "fixture"}, nil},
		{"session filter", []string{"session", "-a", "fixture"}, nil},
		{"main agent only", []string{"-a", "--subagents", "exclude"}, nil},
		{"subagents only", []string{"-a", "--subagents", "only"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCapturedCLI(t, append(tc.args, "--json")...)
			if code != 0 {
				t.Fatalf("exit=%d stderr=%s", code, stderr)
			}
			var rep report.Report
			if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if strings.Contains(stdout, `"recorded_payments"`) {
					t.Fatalf("report allocated account payments: %s", stdout)
				}
				return
			}
			if rep.RecordedPayments == nil || !reflect.DeepEqual(rep.RecordedPayments.Totals, tc.want) {
				t.Fatalf("payments = %+v, want %+v", rep.RecordedPayments, tc.want)
			}
			// one million input tokens at $3 per million
			if rep.WindowFrom != "2026-10-08" || rep.Totals.Cost != 3 {
				t.Fatalf("usage window starts %q and cost is %g, want 2026-10-08 and 3", rep.WindowFrom, rep.Totals.Cost)
			}
		})
	}

	code, stdout, stderr := runCapturedCLI(t, "-a", "--plain", "--no-color")
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}
	for _, label := range []string{"$3.00", "Configured plan cost", "$1.00", "Recorded payments (EUR)",
		"EUR 33.00", "USD 7.00", "GBP -0.05", "Example A", "Example B", "all recorded payment dates"} {
		if !strings.Contains(stdout, label) {
			t.Errorf("missing %q in %s", label, stdout)
		}
	}

	for _, cmd := range []string{"summary", "daily"} {
		code, stdout, stderr := runCapturedCLI(t, cmd, "-a", "--agent", "codex", "--plain", "--no-color")
		if code != 0 || !strings.Contains(stdout, "No usage matched those filters.") ||
			!strings.Contains(stdout, "Recorded payments (GBP)") || !strings.Contains(stdout, "GBP -0.05") {
			t.Errorf("%s with payments only, exit=%d stdout=%s stderr=%s", cmd, code, stdout, stderr)
		}
	}

	code, stdout, stderr = runCapturedCLI(t, "daily", "--since", "2025-01-01", "--until", "2025-01-01", "--no-cost", "--plain", "--no-color")
	if code != 0 || strings.TrimSpace(stdout) != "No usage matched those filters." {
		t.Errorf("daily --no-cost with payments only, exit=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

func TestPaymentReportRejectsInvalidBillingConfig(t *testing.T) {
	isolatedMachine(t)
	path := filepath.Join(t.TempDir(), "plans.json")
	t.Setenv("DAGDA_PLANS_FILE", path)
	for _, tc := range []struct{ name, fields, want string }{
		{"fractional", `"date":"2026-10-08","currency":"EUR","amount_minor":1.23`, "cannot unmarshal number"},
		{"missing amount", `"date":"2026-10-08","currency":"EUR"`, "amount_minor is required"},
		{"null amount", `"date":"2026-10-08","currency":"EUR","amount_minor":null`, "amount_minor is required"},
		{"invalid date", `"date":"2026-02-30","currency":"EUR","amount_minor":100`, "invalid date"},
		{"unsupported currency", `"date":"2026-10-08","currency":"JPY","amount_minor":100`, "unsupported currency"},
		{"unknown agent", `"agent":"claude-code","date":"2026-10-08","currency":"EUR","amount_minor":100`, "unknown agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"payments":[{"id":"fixture","provider":"Example",` + tc.fields + `}]}`
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runCapturedCLI(t, "-a", "--json")
			if code != 1 || stdout != "" || !strings.Contains(stderr, "billing configuration") || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want billing error containing %q", code, stdout, stderr, tc.want)
			}
			// a filter that omits payments must not hide a bad ledger
			if code, _, _ := runCapturedCLI(t, "-a", "--json", "--model", "sonnet"); code != 1 {
				t.Fatalf("model-filtered report exit=%d, want 1", code)
			}
		})
	}
}
