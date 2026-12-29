package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/contract"
)

// The types below are the part of the OTLP/HTTP JSON encoding that one trace for each run needs.
// ponytail: written by hand, because the OpenTelemetry SDK brings gRPC and a dozen modules for this.
type (
	attr struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	}
	event struct {
		Time  string `json:"timeUnixNano"`
		Name  string `json:"name"`
		Attrs []attr `json:"attributes"`
	}
	span struct {
		TraceID string         `json:"traceId"`
		SpanID  string         `json:"spanId"`
		Name    string         `json:"name"`
		Kind    int            `json:"kind"`
		Start   string         `json:"startTimeUnixNano"`
		End     string         `json:"endTimeUnixNano"`
		Attrs   []attr         `json:"attributes"`
		Events  []event        `json:"events"`
		Status  map[string]any `json:"status"`
	}
)

func text(k, v string) attr { return attr{k, map[string]any{"stringValue": v}} }
func number(k string, v int64) attr {
	return attr{k, map[string]any{"intValue": strconv.FormatInt(v, 10)}}
}
func money(k string, v float64) attr {
	return attr{k, map[string]any{"doubleValue": v}}
}

func nano(at string) string {
	t, _ := time.Parse(time.RFC3339Nano, at)
	return strconv.FormatInt(t.UnixNano(), 10)
}

// spans makes one span for each run that ended in records after seq. A run starts with gate.start.
// Ticket text and logs stay here: only names, numbers and hashes leave.
func spans(recs []Record, after int) []span {
	type run struct {
		first  Record
		events []event
		usage  contract.Usage
	}
	open := map[string]*run{}
	var out []span
	for _, r := range recs {
		if r.Action == "gate.start" || open[r.Job] == nil {
			open[r.Job] = &run{first: r}
		}
		o := open[r.Job]
		o.events = append(o.events, event{nano(r.At), r.Action, []attr{number("proofmill.audit.seq", int64(r.Seq)), text("proofmill.audit.hash", r.Hash)}})
		var s Spend
		if r.Action == "usage" && json.Unmarshal(r.Detail, &s) == nil {
			o.usage = contract.Usage{InputTokens: o.usage.InputTokens + s.Usage.InputTokens, OutputTokens: o.usage.OutputTokens + s.Usage.OutputTokens, USD: o.usage.USD + s.Usage.USD}
		}
		state, ended := strings.CutPrefix(r.Action, "job.")
		if !ended {
			continue
		}
		delete(open, r.Job)
		if r.Seq <= after {
			continue
		}
		id := sha256.Sum256([]byte(o.first.Hash)) // the same run gets the same trace when it is sent twice
		code := 1
		if state == "failed" || state == "refused" {
			code = 2
		}
		out = append(out, span{TraceID: hex.EncodeToString(id[:16]), SpanID: hex.EncodeToString(id[16:24]), Name: "proofmill.job", Kind: 1,
			Start: nano(o.first.At), End: nano(r.At), Events: o.events, Status: map[string]any{"code": code},
			Attrs: []attr{text("proofmill.job", r.Job), text("proofmill.state", state), text("proofmill.actor", r.Actor),
				number("gen_ai.usage.input_tokens", o.usage.InputTokens), number("gen_ai.usage.output_tokens", o.usage.OutputTokens), money("proofmill.cost.usd", o.usage.USD)}})
	}
	return out
}

// Send posts the runs that ended after record seq to an OTLP/HTTP endpoint, such as
// http://127.0.0.1:4318, and returns the number of the last record it looked at.
func Send(ctx context.Context, endpoint, path string, after int) (sent, last int, err error) {
	recs, err := Read(path)
	if err != nil || len(recs) == 0 {
		return 0, after, err
	}
	last = recs[len(recs)-1].Seq
	list := spans(recs, after)
	if len(list) == 0 {
		return 0, last, nil
	}
	body, err := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []attr{text("service.name", "proofmill")}},
		"scopeSpans": []any{map[string]any{"scope": map[string]string{"name": "proofmill/audit"}, "spans": list}}}}})
	if err != nil {
		return 0, after, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(endpoint, "/")+"/v1/traces", bytes.NewReader(body))
	if err != nil {
		return 0, after, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, after, err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, after, fmt.Errorf("%s answered %s", endpoint, resp.Status)
	}
	return len(list), last, nil
}
