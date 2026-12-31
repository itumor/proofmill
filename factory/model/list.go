package model

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/internal/pricing"
)

const (
	maxNames  = 200     // of one list
	maxName   = 200     // characters of one name
	maxAnswer = 4 << 20 // bytes of an answer that are read
)

// ListClient returns a client for List. It follows no redirect, so the key stays with the address of the settings.
func ListClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Lists reports whether List can ask this provider.
func Lists(provider string) bool {
	return slices.Contains([]string{"anthropic", "openai", "openai-compatible"}, provider)
}

// List asks the server of m with GET /v1/models which models it has. Its errors are words of this program:
// they hold no key, no address and nothing that the server said.
func List(ctx context.Context, client *http.Client, m config.Model, key string) ([]ports.Offer, error) {
	at := cmp.Or(m.URL, map[string]string{"anthropic": "https://api.anthropic.com", "openai": "https://api.openai.com/v1"}[m.Provider])
	base, err := url.Parse(strings.TrimSuffix(at, "/"))
	if err != nil || !Lists(m.Provider) || base.Host == "" || base.Scheme != "http" && base.Scheme != "https" || base.User != nil {
		return nil, errors.New("its address in the settings is not valid")
	}
	path := "/models" // the address holds /v1 already
	if m.Provider == "anthropic" {
		path = "/v1/models"
		base.RawQuery = "limit=1000"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base.JoinPath(path).String(), nil)
	if err != nil {
		return nil, errors.New("its address in the settings is not valid")
	}
	req.Header.Set("Accept", "application/json")
	if m.Provider == "anthropic" {
		req.Header.Set("X-Api-Key", key)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, lost(ctx)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("the server refused the key with status %d", resp.StatusCode)
	default:
		return nil, fmt.Errorf("the server answered with status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if len(b) > maxAnswer {
		return nil, errors.New("the answer of the server is too large")
	} else if err != nil {
		return nil, lost(ctx)
	}
	var said struct {
		Data []struct {
			ID           string          `json:"id"`
			Created      any             `json:"created"`
			Capabilities json.RawMessage `json:"capabilities"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &said) != nil || said.Data == nil {
		return nil, errors.New("the answer of the server is no list of models")
	}
	born := map[string]float64{} // OpenAI sorts by nothing, and Anthropic has the newest first
	var out []ports.Offer
	for _, x := range said.Data {
		out = append(out, ports.Offer{Name: x.ID, Efforts: reported(x.Capabilities)})
		born[x.ID], _ = x.Created.(float64)
	}
	slices.SortStableFunc(out, func(a, b ports.Offer) int { return cmp.Compare(born[b.Name], born[a.Name]) })
	if out = Trim(out); len(out) == 0 {
		return nil, errors.New("the server named no model")
	}
	return out, nil
}

func lost(ctx context.Context) error {
	if ctx.Err() != nil {
		return errors.New("the server did not answer in time")
	}
	return errors.New("the server cannot be reached")
}

// reported reads the thinking levels in the capabilities of a model: nil when they say nothing about them.
func reported(capabilities json.RawMessage) []string {
	var c struct {
		Effort map[string]json.RawMessage `json:"effort"`
	}
	if json.Unmarshal(capabilities, &c) != nil || c.Effort == nil {
		return nil
	}
	out := []string{}
	var any bool
	if json.Unmarshal(c.Effort["supported"], &any) == nil && !any {
		return out
	}
	for _, name := range slices.Sorted(maps.Keys(c.Effort)) {
		var level struct {
			Supported bool `json:"supported"`
		}
		if json.Unmarshal(c.Effort[name], &level) == nil && level.Supported {
			out = append(out, name)
		}
	}
	return out
}

// Trim keeps the first 200 names of a list that comes from outside. It drops names that are empty, longer than
// 200 characters or there twice; a name that is cut off would be the name of another model.
func Trim(list []ports.Offer) (out []ports.Offer) {
	seen := map[string]bool{"": true}
	for _, o := range list {
		o.Name = strings.TrimSpace(o.Name)
		if seen[o.Name] || utf8.RuneCountInString(o.Name) > maxName {
			continue
		}
		seen[o.Name] = true
		if out = append(out, o); len(out) == maxNames {
			break
		}
	}
	return out
}

// HasPrice reports whether a job can use a model of provider: its price is known, or the server is one's own.
func HasPrice(c *config.Config, provider, name string) bool {
	p, err := Price(c, name)
	return err == nil && (provider == "openai-compatible" || p.Input > 0 && p.Output > 0)
}

// builtin holds the names with a price in the table of the binary, by the provider of the settings.
var builtin = sync.OnceValue(func() map[string][]string {
	table, err := pricing.EmbeddedTable()
	if err != nil {
		return nil
	}
	var all map[string]struct {
		Provider string `json:"litellm_provider"`
	}
	if json.Unmarshal(table.Encode(), &all) != nil {
		return nil
	}
	out := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		provider := map[string]string{"anthropic": "anthropic", "openai": "openai", "bedrock": "bedrock", "bedrock_converse": "bedrock",
			"vertex_ai-anthropic_models": "vertex"}[all[name].Provider]
		if provider == "vertex" {
			name = strings.TrimPrefix(name, "vertex_ai/")
		}
		if provider != "" && !strings.Contains(name, "/") && !strings.HasPrefix(name, "ft:") { // prices for a region or for tuning, not names
			out[provider] = append(out[provider], name)
		}
	}
	// Bedrock has more names than a list can show, and Claude Code speaks only to Claude.
	slices.SortStableFunc(out["bedrock"], func(a, b string) int {
		return cmp.Compare(strings.Index(b, "claude"), -1) - cmp.Compare(strings.Index(a, "claude"), -1)
	})
	return out
})

// Priced lists the models of provider whose price is known: those of model_choice.prices, then the table in the
// binary. A name in the settings that the table has for another provider is left out.
func Priced(c *config.Config, provider string) []ports.Offer {
	elsewhere := map[string]bool{}
	for other, names := range builtin() {
		for _, name := range names {
			if other != provider && !slices.Contains(builtin()[provider], name) {
				elsewhere[name] = true
			}
		}
	}
	prices, _ := c.Feature("model_choice").Settings["prices"].(map[string]any)
	own := slices.DeleteFunc(slices.Sorted(maps.Keys(prices)), func(name string) bool { return elsewhere[name] })
	var out []ports.Offer
	for _, name := range slices.Concat(own, builtin()[provider]) {
		if p, known, err := price(c, name); err == nil && known && (provider == "openai-compatible" || p.Input > 0 && p.Output > 0) {
			out = append(out, ports.Offer{Name: name})
		}
	}
	return Trim(out)
}
