// Package plan writes the plan of a job (feature 2).
package plan

import (
	"context"
	"errors"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

func init() {
	ports.Register("plan", "builtin", func(ports.Env) (ports.Planner, error) { return fromTicket{}, nil })
}

// fromTicket uses the plan that a person wrote in the ticket.
// ponytail: a model writes the plan once the Judge workstream lands.
type fromTicket struct{}

func (fromTicket) Plan(_ context.Context, in ports.PlanIn) (contract.Plan, contract.Usage, error) {
	if in.Given == nil {
		return contract.Plan{}, contract.Usage{}, errors.New("the ticket has no plan")
	}
	return *in.Given, contract.Usage{}, nil
}
