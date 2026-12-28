package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/proxy"
	"github.com/sortie-ai/sortie/internal/pricing"
)

// Upstream returns what the model proxy of a role needs, with the key. Only the sandbox provider
// calls it, and only to hand the result to the proxy. It returns nil for a role without a model.
func Upstream(c *config.Config, role string) (*proxy.Upstream, error) {
	if c == nil {
		return nil, nil
	}
	m, ok := c.Models[role]
	if !ok && len(c.Models) == 0 || m.Provider == "stub" {
		return nil, nil // the fixed command from the sandbox block needs no model
	}
	if !ok {
		return nil, fmt.Errorf("no model for role %s", role)
	}
	price, err := Price(c, m.Model)
	if err != nil {
		return nil, err
	}
	if m.Provider != "openai-compatible" && (price.Input <= 0 || price.Output <= 0) { // without a price, no limit could hold
		return nil, fmt.Errorf("the price of model %s is not known; set it in model_choice.prices", m.Model)
	}
	up := &proxy.Upstream{Provider: m.Provider, URL: m.URL, Model: m.Model, Price: price}
	if m.Key != "" {
		if up.Key, err = config.Secret(m.Key); err != nil {
			return nil, err
		}
	}
	return up, nil
}

// Price returns the price for one million tokens, from model_choice.prices or the table in the
// binary. It is zero for a model that neither knows.
func Price(c *config.Config, name string) (proxy.Price, error) {
	var set struct {
		Prices map[string]json.RawMessage `json:"prices"`
	}
	b, err := json.Marshal(c.Feature("model_choice").Settings)
	if err == nil {
		err = json.Unmarshal(b, &set)
	}
	if err != nil {
		return proxy.Price{}, fmt.Errorf("the model_choice settings are not valid: %w", err)
	}
	if raw, ok := set.Prices[name]; ok {
		var p struct {
			Input      *float64 `json:"input"`
			Output     *float64 `json:"output"`
			CacheRead  *float64 `json:"cache_read"`
			CacheWrite *float64 `json:"cache_write"`
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&p); err != nil || p.Input == nil || p.Output == nil {
			return proxy.Price{}, fmt.Errorf("model_choice.prices.%s needs input and output, and may have cache_read and cache_write", name)
		}
		if p.CacheRead == nil {
			p.CacheRead = p.Input
		}
		if p.CacheWrite == nil {
			p.CacheWrite = p.Input
		}
		if min(*p.Input, *p.Output, *p.CacheRead, *p.CacheWrite) < 0 {
			return proxy.Price{}, fmt.Errorf("model_choice.prices.%s has a price below zero", name)
		}
		return proxy.Price{Input: *p.Input, Output: *p.Output, CacheRead: *p.CacheRead, CacheWrite: *p.CacheWrite}, nil
	}
	table, err := pricing.EmbeddedTable()
	if err != nil {
		return proxy.Price{}, err
	}
	base, _, _ := strings.Cut(name, "@") // Vertex writes the version after an @
	for _, key := range []string{name, "vertex_ai/" + name, base} {
		e, ok := table.Lookup(key)
		if !ok || e.InputPerToken == nil || e.OutputPerToken == nil {
			continue
		}
		in := *e.InputPerToken
		or := func(p *float64) float64 {
			if p == nil {
				return in * 1e6
			}
			return *p * 1e6
		}
		return proxy.Price{Input: in * 1e6, Output: *e.OutputPerToken * 1e6, CacheRead: or(e.CacheReadPerToken), CacheWrite: or(e.CacheWritePerToken)}, nil
	}
	return proxy.Price{}, nil
}
