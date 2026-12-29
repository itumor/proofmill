// Package engine lets another factory write the change: `engine: exec:./other-factory` in a route.
//
// The other factory is a provider of the port sandbox. It gets the source, the plan and the limits,
// and returns a patch. It gets no credential of ours, and it cannot push, open or approve
// anything. Its patch passes the same checks, gates and audit as any other, and its own evidence is
// only a log line.
//
//	features:
//	  sandbox:
//	    on: true
//	    engine: { timeout_s: 1800, env: { OTHER_FACTORY_TOKEN: env:PROOFMILL_OTHER_FACTORY } }
package engine

import (
	"errors"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/provider"
)

func init() {
	config.Engines = append(config.Engines, "exec")
	ports.NewEngine = New
}

func New(e ports.Env, command string) (ports.Sandbox, error) {
	settings := map[string]any{}
	if v, ok := e.Config.Feature("sandbox").Settings["engine"]; ok {
		if settings, ok = v.(map[string]any); !ok {
			return nil, errors.New("sandbox.engine must be a block of settings")
		}
	}
	p, err := provider.Parse(e.Config.Dir, command, settings)
	if err == nil {
		p.Dir = e.Config.Home("exec:" + command)
	}
	return provider.Sandbox{P: p}, err
}
