package proxy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
)

// Tokens are disjoint: cached input is not part of Input.
type Tokens struct{ Input, CacheRead, CacheWrite, CacheWriteLong, Output int64 }

// Price is in USD for one million tokens.
type Price struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
}

func (p Price) cost(t Tokens) float64 {
	return (float64(t.Input)*p.Input + float64(t.CacheRead)*p.CacheRead + float64(t.CacheWrite)*p.CacheWrite +
		float64(t.CacheWriteLong)*2*p.Input + float64(t.Output)*p.Output) / 1e6
}

// meter reads the usage out of a response while it passes. It accepts JSON, server-sent events and
// the binary event stream of Bedrock.
type meter struct {
	kind   string // content type
	buf    []byte
	tokens Tokens
	found  bool // a final figure came
	broken bool
}

const maxEvent = 32 << 20

func (m *meter) Write(p []byte) (int, error) {
	if m.broken {
		return len(p), nil
	}
	m.buf = append(m.buf, p...)
	switch {
	case strings.HasPrefix(m.kind, "text/event-stream"):
		for {
			i := bytes.IndexByte(m.buf, '\n')
			if i < 0 {
				break
			}
			m.line(m.buf[:i])
			m.buf = m.buf[i+1:]
		}
	case strings.HasPrefix(m.kind, "application/vnd.amazon.eventstream"):
		for len(m.buf) >= 12 {
			size, headers := int(binary.BigEndian.Uint32(m.buf)), int(binary.BigEndian.Uint32(m.buf[4:]))
			if size < 16 || size > maxEvent || headers > size-16 {
				m.broken = true
				return len(p), nil
			}
			if len(m.buf) < size {
				break
			}
			m.event(m.buf[12+headers : size-4])
			m.buf = m.buf[size:]
		}
	}
	if len(m.buf) > maxEvent {
		m.buf, m.broken = nil, true
	}
	return len(p), nil
}

// done reads what is left and reports whether the response held a usage figure.
func (m *meter) done() (Tokens, bool) {
	switch {
	case strings.HasPrefix(m.kind, "text/event-stream"):
		m.line(m.buf)
	case strings.HasPrefix(m.kind, "application/vnd.amazon.eventstream"):
	default:
		m.event(m.buf)
	}
	return m.tokens, m.found && !m.broken
}

func (m *meter) line(b []byte) {
	if data, ok := bytes.CutPrefix(b, []byte("data:")); ok {
		m.event(bytes.TrimSpace(data))
	}
}

type usageJSON struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	CacheWrite    int64  `json:"cache_creation_input_tokens"`
	CacheCreation struct {
		Long int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	InputDetails *struct {
		Cached  int64 `json:"cached_tokens"`
		Written int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`

	Prompt        *int64 `json:"prompt_tokens"`
	Completion    *int64 `json:"completion_tokens"`
	PromptDetails struct {
		Cached  int64 `json:"cached_tokens"`
		Written int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`

	InputC      *int64 `json:"inputTokens"`
	OutputC     *int64 `json:"outputTokens"`
	CacheReadC  int64  `json:"cacheReadInputTokens"`
	CacheWriteC int64  `json:"cacheWriteInputTokens"`
}

func (m *meter) event(b []byte) {
	var v struct {
		Bytes    string     `json:"bytes"` // Bedrock wraps the event of the model
		Usage    *usageJSON `json:"usage"`
		Message  struct{ Usage *usageJSON }
		Response struct{ Usage *usageJSON }
	}
	if json.Unmarshal(b, &v) != nil {
		return
	}
	if v.Bytes != "" {
		if inner, err := base64.StdEncoding.DecodeString(v.Bytes); err == nil {
			m.event(inner)
		}
		return
	}
	if v.Message.Usage != nil { // the start of a message; its output figure is not the final one
		m.add(v.Message.Usage)
	}
	for _, u := range []*usageJSON{v.Usage, v.Response.Usage} {
		if u != nil && m.add(u) {
			m.found = true
		}
	}
}

func val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// add keeps the highest figure of each class: every API repeats running totals. It reports whether
// the figure makes sense.
func (m *meter) add(u *usageJSON) bool {
	if u.Input == nil && u.Output == nil && u.Prompt == nil && u.Completion == nil && u.InputC == nil && u.OutputC == nil {
		return false
	}
	var t Tokens
	switch {
	case u.Prompt != nil || u.Completion != nil: // OpenAI chat: cached tokens are part of the prompt
		d := u.PromptDetails
		t = Tokens{Input: val(u.Prompt) - d.Cached - d.Written, CacheRead: d.Cached, CacheWrite: d.Written, Output: val(u.Completion)}
	case u.InputC != nil || u.OutputC != nil: // Bedrock converse
		t = Tokens{Input: val(u.InputC), CacheRead: u.CacheReadC, CacheWrite: u.CacheWriteC, Output: val(u.OutputC)}
	case u.InputDetails != nil: // OpenAI responses
		d := u.InputDetails
		t = Tokens{Input: val(u.Input) - d.Cached - d.Written, CacheRead: d.Cached, CacheWrite: d.Written, Output: val(u.Output)}
	default: // Anthropic
		// Only the first event says how much of it is for one hour, the later ones repeat the sum.
		long := min(max(u.CacheCreation.Long, m.tokens.CacheWriteLong), u.CacheWrite)
		t = Tokens{Input: val(u.Input), CacheRead: u.CacheRead, CacheWrite: u.CacheWrite - long, CacheWriteLong: long, Output: val(u.Output)}
	}
	if min(t.Input, t.CacheRead, t.CacheWrite, t.CacheWriteLong, t.Output) < 0 {
		m.broken = true
		return false
	}
	o := &m.tokens
	o.Input, o.CacheRead, o.CacheWrite = max(o.Input, t.Input), max(o.CacheRead, t.CacheRead), max(o.CacheWrite, t.CacheWrite)
	o.CacheWriteLong, o.Output = max(o.CacheWriteLong, t.CacheWriteLong), max(o.Output, t.Output)
	return true
}
