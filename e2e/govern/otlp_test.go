package govern

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/contract"
)

const collector = "otel/opentelemetry-collector:0.142.0"

// The OpenTelemetry collector itself has to understand what we send.
func TestOpenTelemetryCollector(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	name := "proofmill-govern-otel-" + random()
	docker(t, "run", "-d", "--pull", "missing", "--name", name, "--label", "proofmill.ws=govern", "--memory", "256m",
		"-p", fmt.Sprintf("127.0.0.1:%d:4318", port), collector,
		"--config=yaml:receivers::otlp::protocols::http::endpoint: 0.0.0.0:4318",
		"--config=yaml:exporters::debug::verbosity: detailed",
		"--config=yaml:service::pipelines::traces::receivers: [otlp]",
		"--config=yaml:service::pipelines::traces::exporters: [debug]",
		"--config=yaml:service::telemetry::metrics::level: none")
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", "-v", name).Run() })

	dir := t.TempDir()
	log, err := audit.Open(audit.File(dir))
	if err != nil {
		t.Fatal(err)
	}
	log.Append("otto", "gate.start", "T-7", nil)
	log.Append("otto", "usage", "T-7", audit.Spend{Role: "writer", Model: "m", Usage: contract.Usage{InputTokens: 1200, OutputTokens: 34, USD: .25, Measured: true}})
	log.Append("otto", "job.refused", "T-7", nil)
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	wait(t, "the collector accepts the trace", func() bool {
		n, err := audit.SendNew(t.Context(), endpoint, dir)
		return err == nil && n == 1
	})
	wait(t, "the collector prints the trace", func() bool {
		out := docker(t, "logs", name)
		for _, want := range []string{"Name           : proofmill.job", "proofmill.job: Str(T-7)", "gen_ai.usage.input_tokens: Int(1200)",
			"proofmill.cost.usd: Double(0.25)", "Status code    : Error", "service.name: Str(proofmill)", "Name: job.refused"} {
			if !strings.Contains(out, want) {
				return false
			}
		}
		return true
	})
}
