// Package gates decides whether an actor may do an action. The default is deny.
package gates

import "slices"

const PolicyVersion = "builtin-1"

type Request struct {
	Actor, Role, Action, Requester string
}

var allowed = map[string][]string{
	"viewer":   {"read"},
	"operator": {"read", "start", "cancel"},
	"approver": {"read", "approve"},
	"admin":    {"read", "start", "cancel", "approve", "configure"},
}

// Authorize returns the decision and its reason.
func Authorize(r Request) (bool, string) {
	if r.Actor == "" {
		return false, "no actor"
	}
	if !slices.Contains(allowed[r.Role], r.Action) {
		return false, "role " + r.Role + " may not " + r.Action
	}
	if r.Action == "approve" && (r.Requester == "" || r.Requester == r.Actor) {
		return false, "the requester cannot approve the same job"
	}
	return true, "role " + r.Role + " may " + r.Action
}
