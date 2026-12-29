// Package model chooses harness and model for a role and prices what it used (feature 13).
package model

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/proxy"
)

func init() {
	ports.Register("model_choice", "builtin", func(e ports.Env) (ports.Models, error) { return choice{e.Config}, nil })
}

type choice struct{ c *config.Config }

// Worker returns the image and command of a role. A caller may append one argument, the prompt.
// Without it the worker gets the task of the writer.
func (x choice) Worker(role string) (ports.Worker, error) {
	m, ok := x.c.Models[role]
	if !ok {
		return x.fixed(role)
	}
	if m.Harness == "stub" {
		return x.fixed("writer")
	}
	var set struct {
		Images map[string]string `json:"images"`
	}
	b, err := json.Marshal(x.c.Feature("model_choice").Settings)
	if err == nil {
		err = json.Unmarshal(b, &set)
	}
	if err != nil {
		return ports.Worker{}, fmt.Errorf("the model_choice settings are not valid: %w", err)
	}
	image := set.Images[m.Harness]
	if image == "" {
		image = images[m.Harness]
	}
	if image == "" {
		return ports.Worker{}, fmt.Errorf("role %s needs an image with %s; set it in model_choice.images", role, m.Harness)
	}
	script, err := harness(m)
	if err != nil {
		return ports.Worker{}, err
	}
	// The proxy would refuse these later. Here the answer comes before a job starts.
	up, err := Upstream(x.c, role)
	if err == nil && up != nil {
		_, err = proxy.NewModel(*up, nil)
	}
	if err != nil {
		return ports.Worker{}, fmt.Errorf("role %s: %w", role, err)
	}
	return ports.Worker{Image: image, Command: []string{"sh", "-c", prompt + script, "harness"}, Model: m.Provider + "/" + m.Model}, nil
}

// fixed runs the command from the sandbox block, without a model.
func (x choice) fixed(role string) (ports.Worker, error) {
	s := x.c.Feature("sandbox").Settings
	image, _ := s["image"].(string)
	var command []string
	list, _ := s["command"].([]any)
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
