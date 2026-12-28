// Package checks judges patches: tests (feature 6), review agent (7) and deeper checks (8).
package checks

import (
	"context"
	"fmt"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

func init() {
	ports.Register("tests", "builtin", func(ports.Env) (ports.Check, error) { return acceptance{}, nil })
}

// acceptance runs the plan's checks in a fresh sandbox, so that the writer's word is not the proof.
type acceptance struct{}

func (acceptance) Check(ctx context.Context, in ports.CheckIn) ([]contract.Evidence, contract.Usage, error) {
	var out []contract.Evidence
	for _, c := range in.Plan.AcceptanceChecks {
		o, err := in.Sandbox.Run(ctx, ports.Run{Image: in.Image, Source: in.Clone, Plan: in.Plan, Ticket: in.Ticket,
			Command: []string{"sh", "-c", c.Command}, Limits: contract.Limits{CPU: 1, MemoryMB: 1024, TimeoutS: 600}})
		if err != nil {
			return out, contract.Usage{}, err
		}
		e := contract.Evidence{Name: c.Name, Result: "passed", Summary: fmt.Sprintf("exit code %d", o.ExitCode), Log: o.Log}
		if o.ExitCode != 0 {
			e.Result = "failed"
		}
		out = append(out, e)
	}
	return out, contract.Usage{}, nil
}
