// Package gates decides who may do what (feature 11). The default is deny.
package gates

import (
	"context"
	"slices"

	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

const policyVersion = "builtin-1"

func init() {
	ports.Register("gates", "builtin", func(ports.Env) (ports.Gates, error) { return builtin{}, nil })
}

type builtin struct{}

var allowed = map[string][]string{
	"viewer":   {"read"},
	"operator": {"read", "start", "cancel"},
	"approver": {"read", "approve"},
	"admin":    {"read", "start", "cancel", "approve", "configure"},
}

func decide(allow bool, reason string) ports.Decision {
	return ports.Decision{Allow: allow, Reason: reason, Policy: policyVersion}
}

func (builtin) Authorize(r ports.AuthRequest) ports.Decision {
	if r.Actor == "" {
		return decide(false, "no actor")
	}
	if !slices.Contains(allowed[r.Role], r.Action) {
		return decide(false, "role "+r.Role+" may not "+r.Action)
	}
	if r.Action == "approve" && (r.Requester == "" || r.Requester == r.Actor) {
		return decide(false, "the requester cannot approve the same job")
	}
	return decide(true, "role "+r.Role+" may "+r.Action)
}

// ponytail: every plan is approved by rule, because a person still merges. Approval by a person,
// shadow and auto come with the Govern workstream.
func (builtin) Approved(context.Context, string, string, contract.Plan) (ports.Decision, error) {
	return decide(true, "by rule: a person merges"), nil
}

func (builtin) Opened(context.Context, ports.Opened) (ports.Decision, error) {
	return decide(false, "level propose: a person merges"), nil
}
