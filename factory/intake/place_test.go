package intake

import (
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// Two projects share one connection, and each reads its own tickets.
func TestPlaceOfTheProject(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	route := func(path, repo string) (r config.Route) {
		r.From.Connection, r.To.Connection, r.From.Path, r.To.Repos = "gh", "gh", path, []string{repo}
		return r
	}
	c := &config.Config{Connections: map[string]config.Connection{"gh": {Type: "github", Token: "env:PROOFMILL_TEST_TOKEN"}},
		Routes: []config.Route{route("ops/tickets", "ops/infra"), route("", "shop/web")}}
	for i, want := range []string{"ops/tickets", "shop/web"} {
		in, err := newIntake(ports.Env{Config: c, Route: c.Routes[i]})
		if err != nil {
			t.Fatal(err)
		}
		if got := in.(*tracker).project; got != want {
			t.Errorf("route %d reads %s, not %s", i, got, want)
		}
	}
	c.Connections["other"] = config.Connection{Type: "github", Token: "env:PROOFMILL_TEST_TOKEN", URL: "https://github.example.com"}
	same := route("ops/tickets", "x/y")
	same.From.Connection = "other"
	c.Routes = append(c.Routes, same)
	if _, err := newIntake(ports.Env{Config: c, Route: c.Routes[0]}); err == nil {
		t.Error("two servers with a place of the same name would give two jobs one name")
	}
}
