package gates

import (
	"testing"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/policy"
	"github.com/sortie-ai/sortie/factory/ports"
)

func TestAuthorize(t *testing.T) {
	builtin, err := policy.Load(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		r    ports.AuthRequest
		want bool
	}{
		{ports.AuthRequest{Actor: "a", Role: "operator", Action: "start", Requester: ""}, true},
		{ports.AuthRequest{Actor: "a", Role: "viewer", Action: "start", Requester: ""}, false},
		{ports.AuthRequest{Actor: "a", Role: "nobody", Action: "read", Requester: ""}, false},
		{ports.AuthRequest{Actor: "", Role: "admin", Action: "start", Requester: ""}, false},
		{ports.AuthRequest{Actor: "a", Role: "admin", Action: "merge", Requester: ""}, false},
		{ports.AuthRequest{Actor: "a", Role: "approver", Action: "approve", Requester: "b"}, true},
		{ports.AuthRequest{Actor: "a", Role: "approver", Action: "approve", Requester: "a"}, false},
		{ports.AuthRequest{Actor: "a", Role: "admin", Action: "approve", Requester: "a"}, false},
		{ports.AuthRequest{Actor: "a", Role: "approver", Action: "approve", Requester: ""}, false},
	} {
		if got := builtin.Authorize(c.r); got.Allow != c.want {
			t.Errorf("%+v: %+v", c.r, got)
		}
	}
}
