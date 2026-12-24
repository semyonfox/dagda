package otlp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func TestExporterSendsOTLPLogs(t *testing.T) {
	var bodies []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		var doc map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &doc); err != nil || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		bodies = append(bodies, doc)
	}))
	defer srv.Close()

	exp, err := New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	call := report.Call{TurnRow: report.TurnRow{Timestamp: at, Agent: "claude", SessionID: "s1", Model: "m", Branch: "main", Usage: model.Usage{Input: 7, Output: 3}, Cost: 0.25}, Billing: "subscription"}
	// a full batch goes out on its own, the rest on Flush
	for range batchSize {
		if err := exp.Add(ctx, call); err != nil {
			t.Fatal(err)
		}
	}
	unpriced := call
	unpriced.Unpriced, unpriced.Cost, unpriced.Billing = true, 0, ""
	if err := exp.Add(ctx, unpriced); err != nil {
		t.Fatal(err)
	}
	if err := exp.Add(ctx, report.Call{TurnRow: report.TurnRow{Agent: "claude"}}); err != nil {
		t.Fatal(err)
	}
	if err := exp.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || paths[0] != "/v1/logs" || exp.Sent != batchSize+1 || exp.Undated != 1 {
		t.Fatalf("requests=%d paths=%v sent=%d undated=%d", len(bodies), paths, exp.Sent, exp.Undated)
	}
	rl := bodies[1]["resourceLogs"].([]any)[0].(map[string]any)
	if svc := attr(rl["resource"].(map[string]any)["attributes"], "service.name"); svc["stringValue"] != "dagda" {
		t.Errorf("service.name = %v", svc)
	}
	rec := rl["scopeLogs"].([]any)[0].(map[string]any)["logRecords"].([]any)[0].(map[string]any)
	// OTLP JSON carries 64-bit integers as strings
	if rec["timeUnixNano"] != "1788264000000000000" || attr(rec["attributes"], "gen_ai.usage.input_tokens")["intValue"] != "7" {
		t.Errorf("record = %v", rec)
	}
	if attr(rec["attributes"], "dagda.unpriced")["boolValue"] != true || attr(rec["attributes"], "dagda.list_cost_usd") != nil {
		t.Errorf("an unpriced call must not claim a cost: %v", rec["attributes"])
	}
	first := bodies[0]["resourceLogs"].([]any)[0].(map[string]any)["scopeLogs"].([]any)[0].(map[string]any)["logRecords"].([]any)[0].(map[string]any)
	if attr(first["attributes"], "dagda.list_cost_usd")["doubleValue"] != 0.25 || attr(first["attributes"], "dagda.branch")["stringValue"] != "main" {
		t.Errorf("priced record = %v", first["attributes"])
	}
}

func TestExporterReportsCollectorErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "timestamp too old", http.StatusBadRequest)
	}))
	defer srv.Close()
	exp, err := New(srv.URL+"/v1/logs", "test")
	if err != nil {
		t.Fatal(err)
	}
	_ = exp.Add(context.Background(), report.Call{TurnRow: report.TurnRow{Timestamp: time.Now(), Agent: "codex"}})
	if err := exp.Flush(context.Background()); err == nil || !strings.Contains(err.Error(), "timestamp too old") || exp.Sent != 0 {
		t.Fatalf("err = %v, sent = %d", err, exp.Sent)
	}
	if _, err := New("127.0.0.1:4318", "test"); err == nil {
		t.Error("a URL without a scheme should be refused")
	}
}

func TestExporterCountsRejectedRecords(t *testing.T) {
	replies := []string{
		`{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"timestamp too old"}}`,
		`{"partialSuccess":{"rejectedLogRecords":1}}`,
		`{"partialSuccess":{}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, replies[0])
		replies = replies[1:]
	}))
	defer srv.Close()
	exp, err := New(srv.URL, "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range 3 {
		for range 2 {
			_ = exp.Add(ctx, report.Call{TurnRow: report.TurnRow{Timestamp: time.Now(), Agent: "codex"}})
		}
		if err := exp.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if exp.Sent != 4 || exp.Rejected != 2 || exp.RejectReason != "timestamp too old" {
		t.Fatalf("sent=%d rejected=%d reason=%q", exp.Sent, exp.Rejected, exp.RejectReason)
	}
}

func attr(list any, key string) map[string]any {
	for _, kv := range list.([]any) {
		m := kv.(map[string]any)
		if m["key"] == key {
			return m["value"].(map[string]any)
		}
	}
	return nil
}
