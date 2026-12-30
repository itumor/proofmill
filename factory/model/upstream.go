package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/proxy"
	"github.com/itumor/proofmill/internal/pricing"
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
	if chain := c.Chain(role); c.Failover() && len(chain) > 1 {
		for i, name := range chain {
			price, err := priced(c, m.Provider, name)
			if err != nil {
				return nil, err
			}
			if i > 0 {
				up.Next = append(up.Next, proxy.Entry{Model: name, Price: price})
			}
		}
	}
	if m.Key != "" {
		if up.Key, err = config.Secret(m.Key); err != nil {
			return nil, err
		}
	}
	return up, nil
}

// priced returns the price of one model in a chain. Each entry needs one that is known, because a
// call counts at the price of the model that answered. Only a server of one's own may cost nothing.
func priced(c *config.Config, provider, name string) (proxy.Price, error) {
	p, known, err := price(c, name)
	if err == nil && (!known || provider != "openai-compatible" && (p.Input <= 0 || p.Output <= 0)) {
		err = fmt.Errorf("the price of model %s is not known; set it in model_choice.prices", name)
	}
	return p, err
}

// Unpriced returns one sentence for each model without a known price in a chain of more than one, also
// while failover is off, so that a person can correct it before turning it on.
func Unpriced(c *config.Config) (out []string) {
	for _, role := range slices.Sorted(maps.Keys(c.Further)) {
		m := c.Models[role]
		if m.Provider == "stub" {
			continue
		}
		for _, name := range c.Chain(role) {
			if _, err := priced(c, m.Provider, name); err != nil {
				out = append(out, fmt.Sprintf("The chain of the %s cannot work: %v.", role, err))
			}
		}
	}
	return out
}

// Price returns the price for one million tokens, from model_choice.prices or the table in the
// binary. It is zero for a model that neither knows.
func Price(c *config.Config, name string) (proxy.Price, error) {
	p, _, err := price(c, name)
	return p, err
}

// price also says whether the settings or the table know the model.
func price(c *config.Config, name string) (p proxy.Price, known bool, err error) {
	var set struct {
		Prices map[string]json.RawMessage `json:"prices"`
	}
	b, err := json.Marshal(c.Feature("model_choice").Settings)
	if err == nil {
		err = json.Unmarshal(b, &set)
	}
	if err != nil {
		return proxy.Price{}, false, fmt.Errorf("the model_choice settings are not valid: %w", err)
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
			return proxy.Price{}, false, fmt.Errorf("model_choice.prices.%s needs input and output, and may have cache_read and cache_write", name)
		}
		if p.CacheRead == nil {
			p.CacheRead = p.Input
		}
		if p.CacheWrite == nil {
			p.CacheWrite = p.Input
		}
		if min(*p.Input, *p.Output, *p.CacheRead, *p.CacheWrite) < 0 {
			return proxy.Price{}, false, fmt.Errorf("model_choice.prices.%s has a price below zero", name)
		}
		return proxy.Price{Input: *p.Input, Output: *p.Output, CacheRead: *p.CacheRead, CacheWrite: *p.CacheWrite}, true, nil
	}
	table, err := pricing.EmbeddedTable()
	if err != nil {
		return proxy.Price{}, false, err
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
		return proxy.Price{Input: in * 1e6, Output: *e.OutputPerToken * 1e6, CacheRead: or(e.CacheReadPerToken), CacheWrite: or(e.CacheWritePerToken)}, true, nil
	}
	return proxy.Price{}, false, nil
}
