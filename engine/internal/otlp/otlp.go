// Package otlp sends calls as OpenTelemetry log records over OTLP/HTTP JSON,
// for a collector such as Grafana Alloy or the OpenTelemetry Collector
package otlp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/report"
)

const batchSize = 500

type Exporter struct {
	endpoint string
	version  string
	client   *http.Client
	batch    []logRecord
	Sent     int
	// Rejected counts calls refused in a reply that was otherwise a success
	Rejected     int
	RejectReason string
	// Undated counts calls left out because a log record needs a time
	Undated int
}

// New takes a collector's base URL, such as http://127.0.0.1:4318, or the
// full logs URL ending in /v1/logs
func New(endpoint, version string) (*Exporter, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("--otlp needs an http or https URL, such as http://127.0.0.1:4318")
	}
	if !strings.HasSuffix(u.Path, "/v1/logs") {
		u.Path = strings.TrimSuffix(u.Path, "/") + "/v1/logs"
	}
	return &Exporter{endpoint: u.String(), version: version, client: &http.Client{Timeout: 30 * time.Second}}, nil
}

type anyValue struct {
	StringValue *string  `json:"stringValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
}

type keyValue struct {
	Key   string   `json:"key"`
	Value anyValue `json:"value"`
}

type logRecord struct {
	TimeUnixNano         string     `json:"timeUnixNano"`
	ObservedTimeUnixNano string     `json:"observedTimeUnixNano"`
	SeverityNumber       int        `json:"severityNumber"`
	SeverityText         string     `json:"severityText"`
	Body                 anyValue   `json:"body"`
	Attributes           []keyValue `json:"attributes"`
}

func str(k, v string) keyValue { return keyValue{k, anyValue{StringValue: &v}} }

func num(k string, v int64) keyValue {
	s := strconv.FormatInt(v, 10)
	return keyValue{k, anyValue{IntValue: &s}}
}

// Add queues one call and sends a batch when it is full
func (e *Exporter) Add(ctx context.Context, c report.Call) error {
	if c.Timestamp.IsZero() {
		e.Undated++
		return nil
	}
	u := c.Usage
	attrs := []keyValue{
		str("event.name", "dagda.call"),
		str("gen_ai.request.model", c.Model),
		str("session.id", c.SessionID),
		str("dagda.agent", string(c.Agent)),
		num("gen_ai.usage.input_tokens", u.Input),
		num("gen_ai.usage.output_tokens", u.Output),
		num("dagda.cache_read_tokens", u.CacheRead),
		num("dagda.cache_write_tokens", u.CacheWrite),
	}
	for _, kv := range [][2]string{{"dagda.project", c.Project}, {"dagda.branch", c.Branch}, {"dagda.billing", c.Billing}} {
		if kv[1] != "" {
			attrs = append(attrs, str(kv[0], kv[1]))
		}
	}
	summary := fmt.Sprintf("%s %s %d tokens", c.Agent, c.Model, u.Total())
	if c.Unpriced {
		t := true
		attrs = append(attrs, keyValue{"dagda.unpriced", anyValue{BoolValue: &t}})
		summary += " unpriced"
	} else {
		cost := c.Cost
		attrs = append(attrs, keyValue{"dagda.list_cost_usd", anyValue{DoubleValue: &cost}})
		summary += fmt.Sprintf(" $%.4f list value", c.Cost)
	}
	stamp := strconv.FormatInt(c.Timestamp.UnixNano(), 10)
	e.batch = append(e.batch, logRecord{
		TimeUnixNano: stamp, ObservedTimeUnixNano: stamp,
		SeverityNumber: 9, SeverityText: "INFO",
		Body: anyValue{StringValue: &summary}, Attributes: attrs,
	})
	if len(e.batch) >= batchSize {
		return e.Flush(ctx)
	}
	return nil
}

func (e *Exporter) Flush(ctx context.Context) error {
	if len(e.batch) == 0 {
		return nil
	}
	payload := map[string]any{"resourceLogs": []any{map[string]any{
		"resource": map[string]any{"attributes": []keyValue{str("service.name", "dagda"), str("service.version", e.version)}},
		"scopeLogs": []any{map[string]any{
			"scope":      map[string]any{"name": "dagda", "version": e.version},
			"logRecords": e.batch,
		}},
	}}}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return fmt.Errorf("send to %s: %w", e.endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("send to %s: %s %s", e.endpoint, resp.Status, strings.TrimSpace(string(msg)))
	}
	rejected, reason := partialSuccess(resp.Body, len(e.batch))
	e.Sent += len(e.batch) - rejected
	e.Rejected += rejected
	if rejected > 0 && e.RejectReason == "" {
		e.RejectReason = reason
	}
	e.batch = e.batch[:0]
	return nil
}

// partialSuccess reads the rejections in a 2xx reply. An empty or non-JSON
// body rejects nothing
func partialSuccess(body io.Reader, sent int) (int, string) {
	var reply struct {
		PartialSuccess struct {
			// json.Number takes both spellings of a 64-bit integer in OTLP JSON
			RejectedLogRecords json.Number `json:"rejectedLogRecords"`
			ErrorMessage       string      `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&reply) != nil {
		return 0, ""
	}
	n, err := reply.PartialSuccess.RejectedLogRecords.Int64()
	if err != nil || n <= 0 {
		return 0, ""
	}
	return int(min(n, int64(sent))), strings.TrimSpace(reply.PartialSuccess.ErrorMessage)
}
