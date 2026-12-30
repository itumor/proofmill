package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// shape is one request format. Only the listed fields reach the model server, because a new field
// may choose another model, raise the price, or make the server open an address.
type shape struct {
	fields string
	limit  string // the field with the highest number of output tokens
}

var shapes = map[string]shape{
	"messages": {"messages system tools tool_choice max_tokens stream stop_sequences temperature top_p top_k thinking metadata output_config output_format cache_control anthropic_version anthropic_beta", "max_tokens"},
	"count":    {"messages system tools tool_choice thinking", ""},
	"chat": {"messages tools tool_choice parallel_tool_calls max_tokens max_completion_tokens stream stop temperature top_p response_format reasoning_effort " +
		"seed presence_penalty frequency_penalty user prompt_cache_key verbosity", "max_completion_tokens"},
	"responses": {"input instructions tools tool_choice parallel_tool_calls max_output_tokens stream temperature top_p text reasoning include prompt_cache_key truncation metadata user", "max_output_tokens"},
	"converse":  {"messages system inferenceConfig toolConfig additionalModelRequestFields", "maxTokens"},
}

// format names the shape that a path of the model server takes.
func format(path string) string {
	switch verb := path[strings.LastIndexAny(path, "/:")+1:]; verb {
	case "count_tokens":
		return "count"
	case "completions":
		return "chat"
	case "responses":
		return "responses"
	case "converse", "converse-stream":
		return "converse"
	}
	return "messages"
}

// beta lists the switches of the Anthropic API that change neither price nor reach.
var beta = regexp.MustCompile(`^(claude-code|interleaved-thinking|fine-grained-tool-streaming|prompt-caching|prompt-caching-scope|extended-cache-ttl|token-counting|effort|structured-outputs)-[0-9-]+$`)

func betas(list []string) (out []string) {
	for _, b := range list {
		if b = strings.TrimSpace(b); beta.MatchString(b) {
			out = append(out, b)
		}
	}
	return out
}

const defaultOutput = 16_000 // tokens, for a request that sets no limit of its own

// prepare rewrites a request for a path and returns the most that it can cost.
func (m *Model) prepare(raw []byte, path string) (body []byte, usd float64, err error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var in map[string]any
	if d.Decode(&in) != nil || in == nil {
		return nil, 0, errors.New("the request is not a JSON object")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, 0, errors.New("the request is not one JSON object")
	}
	// These fields would be left out below. A clear answer is better than a silent change.
	for _, k := range []string{"mcp_servers", "container", "background", "web_search_options", "prompt", "conversation", "previous_response_id"} {
		if x := in[k]; x != nil && x != false && x != "" {
			return nil, 0, fmt.Errorf("the model server may not use %s for a worker", k)
		}
	}
	kind := format(path)
	form := shapes[kind]
	v := map[string]any{}
	for _, k := range strings.Fields(form.fields) {
		if x, ok := in[k]; ok && x != nil {
			v[k] = x
		}
	}
	pictures := 0
	for _, k := range []string{"messages", "input", "system"} {
		if err := embedded(v[k], &pictures); err != nil {
			return nil, 0, err
		}
	}
	if err := tools(v["tools"], kind); err != nil {
		return nil, 0, err
	}
	for _, k := range []string{"toolConfig", "additionalModelRequestFields"} {
		if _, ok := v[k].(map[string]any); !ok && v[k] != nil {
			return nil, 0, fmt.Errorf("%s must be an object", k)
		}
	}
	if _, ok := v["anthropic_beta"].([]any); !ok && v["anthropic_beta"] != nil {
		return nil, 0, errors.New("anthropic_beta must be a list")
	}
	if x, ok := v["toolConfig"].(map[string]any); ok {
		v["toolConfig"] = pick(x, "tools", "toolChoice")
		if err := tools(x["tools"], kind); err != nil {
			return nil, 0, err
		}
	}
	if x, ok := v["additionalModelRequestFields"].(map[string]any); ok {
		v["additionalModelRequestFields"] = pick(x, "thinking", "reasoning_config", "reasoningConfig", "top_k")
	}
	if list, ok := v["anthropic_beta"].([]any); ok {
		var names []string
		for _, b := range list {
			s, _ := b.(string)
			names = append(names, s)
		}
		v["anthropic_beta"] = append([]string{}, betas(names)...)
	}

	switch m.up.Provider {
	case "anthropic", "openai", "openai-compatible":
		v["model"] = m.up.Model
	case "vertex":
		if v["anthropic_version"] == nil {
			v["anthropic_version"] = "vertex-2023-10-16"
		}
	case "bedrock":
		delete(v, "stream") // the path says it
	}
	if s, _ := v["stream"].(bool); s && kind == "chat" {
		v["stream_options"] = map[string]any{"include_usage": true}
	}
	if kind == "responses" {
		v["store"] = false // what the server keeps, a later call could use without paying in advance
	}
	out, err := m.limit(v, kind, form.limit)
	if err != nil {
		return nil, 0, err
	}
	if body, err = json.Marshal(v); err != nil {
		return nil, 0, err
	}
	dearest := max(m.up.Price.Input, m.up.Price.CacheWrite, m.up.Price.CacheRead)
	if m.up.Provider != "openai" && m.up.Provider != "openai-compatible" {
		dearest = max(dearest, 2*m.up.Price.Input) // writing to the cache for one hour
	}
	return body, (float64(most(body)+pictures*pictureTokens)*dearest + float64(out)*m.up.Price.Output) / 1e6, nil
}

// reshape turns a request that prepare made into the one for another model of the same server, with
// the path and the highest price of that model. A second pass over the body leaves everything else as it is.
func (m *Model) reshape(to *Model, path string, ready []byte, plain bool) (target string, body []byte, usd float64, err error) {
	m.reading.Lock()
	defer m.reading.Unlock()
	if target, _ = to.target(path); plain {
		target = to.vertex(ready)
	}
	body, usd, err = to.prepare(ready, target)
	return target, body, usd, err
}

// limit leaves exactly one field with the highest number of output tokens in the request, the one
// that the price is computed with. Servers differ in which of two fields they obey.
func (m *Model) limit(v map[string]any, kind, field string) (int64, error) {
	if field == "" {
		return 0, nil
	}
	at := v
	if kind == "converse" {
		c, _ := v["inferenceConfig"].(map[string]any)
		at = pick(c, "maxTokens", "temperature", "topP", "stopSequences")
		v["inferenceConfig"] = at
	}
	if kind == "chat" && at[field] == nil && (at["max_tokens"] != nil || m.up.Provider == "openai-compatible") {
		field = "max_tokens"
	}
	n := int64(defaultOutput)
	if x := at[field]; x != nil {
		num, _ := x.(json.Number)
		i, err := num.Int64()
		if err != nil || i < 1 {
			return 0, fmt.Errorf("%s must be a whole number above zero", field)
		}
		n = i
	}
	if kind == "chat" {
		delete(at, "max_tokens")
	}
	at[field] = n
	return n, nil
}

func pick(from map[string]any, keys ...string) map[string]any {
	out := map[string]any{}
	for _, k := range keys {
		if x, ok := from[k]; ok && x != nil {
			out[k] = x
		}
	}
	return out
}

const pictureTokens = 10_000 // ponytail: above what the current models count for one picture, a table for each model if that changes

// most returns the highest number of tokens that a body can hold. Two letters are at least one
// token together in random text, and every other byte may be a token of its own.
func most(body []byte) int {
	letters := 0
	for _, c := range body {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == ' ' {
			letters++
		}
	}
	return len(body) - letters/2 + 1000 // and the text that a server adds for tools
}

// clientTools are tool types that the harness runs itself, inside the sandbox.
var clientTools = regexp.MustCompile(`^(function|custom|local_shell|apply_patch|(bash|text_editor|computer|memory)_\d+)$`)

// tools refuses tools that the model server runs itself. With them a worker could reach hosts that
// the allow list closes.
func tools(list any, kind string) error {
	if list == nil {
		return nil
	}
	all, ok := list.([]any)
	if !ok {
		return errors.New("tools must be a list")
	}
	for _, t := range all {
		t, ok := t.(map[string]any)
		if !ok {
			return errors.New("a tool must be an object")
		}
		if kind == "converse" {
			for k := range t {
				if k != "toolSpec" && k != "cachePoint" {
					return fmt.Errorf("the model server may not run the tool %s for a worker", k)
				}
			}
			continue
		}
		name, typed := t["type"].(string)
		for k := range t {
			if k != "type" && strings.EqualFold(k, "type") {
				return errors.New("a tool has two types")
			}
		}
		where := func(key string) any { x, _ := t[key].(map[string]any); return x["type"] }
		switch {
		case !typed && t["type"] == nil && t["input_schema"] != nil, clientTools.MatchString(name):
		case name == "shell" && where("environment") == "local", name == "tool_search" && t["execution"] == "client":
		case name == "namespace":
			if err := tools(t["tools"], kind); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the model server may not run the tool %s for a worker", name)
		}
	}
	return nil
}

// embedded refuses content that names an address or a stored file instead of holding the data, and
// counts the pictures.
func embedded(v any, pictures *int) error {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			if err := embedded(x, pictures); err != nil {
				return err
			}
		}
	case map[string]any:
		linked := errors.New("the model server may not open a linked file for a worker")
		kind, _ := v["type"].(string)
		if slices.Contains([]string{"image", "image_url", "input_image", "computer_screenshot"}, kind) || v["image"] != nil {
			*pictures++
		}
		if kind == "item_reference" {
			return errors.New("the model server may not use a stored answer for a worker")
		}
		if source, _ := v["source"].(map[string]any); source != nil {
			format, _ := v["format"].(string)
			packed := format != "" && source["bytes"] != nil && !slices.Contains([]string{"png", "jpeg", "gif", "webp"}, format)
			if packed || kind == "document" && source["type"] != "text" && source["type"] != "content" {
				return errors.New("a document has no known price, so a worker may only send its text")
			}
		}
		if strings.Contains(kind, "audio") || strings.Contains(kind, "video") || v["audio"] != nil || v["video"] != nil {
			return errors.New("sound and video have no known price, so a worker may not send them")
		}
		for k, x := range v {
			k = strings.ToLower(k)
			if kind == "tool_use" && k == "input" { // arguments of an earlier tool call are only text
				continue
			}
			switch {
			case k == "tools" && x != nil:
				if err := tools(x, ""); err != nil {
					return err
				}
				continue
			case k == "input" && v["toolUseId"] != nil:
				continue
			case k == "file_id" || k == "s3location" || k == "file_data" || k == "container_id":
				if x != nil {
					return linked
				}
			case strings.HasSuffix(k, "_url") || strings.HasSuffix(k, "_uri") || k == "url" && kind == "url":
				if o, ok := x.(map[string]any); ok {
					x = o["url"]
				}
				if s, ok := x.(string); x != nil && (!ok || !strings.HasPrefix(s, "data:image/")) {
					return linked
				}
				continue
			}
			if err := embedded(x, pictures); err != nil {
				return err
			}
		}
	}
	return nil
}
