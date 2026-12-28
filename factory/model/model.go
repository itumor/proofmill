// Package model chooses harness and model for a role (feature 13).
package model

import (
	"errors"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/ports"
)

func init() {
	ports.Register("model_choice", "builtin", func(e ports.Env) (ports.Models, error) { return stub{e.Config.Feature("sandbox")}, nil })
}

// stub runs the fixed command from the sandbox block for the writer and has no other role.
type stub struct{ f config.Feature }

func (s stub) Worker(role string) (ports.Worker, error) {
	image, _ := s.f.Settings["image"].(string)
	var command []string
	list, _ := s.f.Settings["command"].([]any)
	for _, a := range list {
		if a, ok := a.(string); ok {
			command = append(command, a)
		}
	}
	if role != "writer" || image == "" || len(command) == 0 {
		return ports.Worker{}, errors.New("no harness for role " + role)
	}
	return ports.Worker{Image: image, Command: command, Model: "stub"}, nil
}
