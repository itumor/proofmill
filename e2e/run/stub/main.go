// Command stub is a model server for tests. It asks the harness to run $STUB_COMMAND, and answers
// with a last sentence when it sees the result. With STUB_LOOP it never stops asking. It writes one
// line for each request, and it refuses requests without $STUB_KEY.
// With STUB_LOGIN=address it is a login server for STUB_WHO instead.
// With STUB_NAMES="name=address ..." it is a name server instead, which writes down every question.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
)

type object = map[string]any

var calls atomic.Int64

func main() {
	if names := os.Getenv("STUB_NAMES"); names != "" {
		answer(strings.Fields(names))
	}
	if address := os.Getenv("STUB_LOGIN"); address != "" {
		fmt.Println(login(address, os.Getenv("STUB_WHO")))
		return
	}
	http.HandleFunc("/", serve)
	fmt.Println(http.ListenAndServe(":8000", nil))
}

func serve(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + r.Header.Get("X-Api-Key")
	var in object
	json.NewDecoder(r.Body).Decode(&in)
	ok := key == os.Getenv("STUB_KEY")
	line, _ := json.Marshal(object{"path": r.URL.Path, "key_ok": ok, "model": in["model"], "tools": names(in)})
	fmt.Println(string(line))
	if !ok {
		w.WriteHeader(401)
		return
	}
	id := fmt.Sprint("call_", calls.Add(1))
	name, args := tool(in)
	program := name == "" && codeMode(in)
	if program {
		name = "exec"
	}
	if done(in) && os.Getenv("STUB_LOOP") == "" {
		name = ""
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(v object) {
		b, _ := json.Marshal(v)
		if t, ok := v["type"].(string); ok {
			fmt.Fprintf(w, "event: %s\n", t)
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		chunk := func(delta object, finish any) {
			event(object{"id": id, "object": "chat.completion.chunk", "created": 1, "model": "stub", "choices": []object{{"index": 0, "delta": delta, "finish_reason": finish}}})
		}
		if name != "" {
			chunk(object{"role": "assistant", "tool_calls": []object{{"index": 0, "id": id, "type": "function", "function": object{"name": name, "arguments": args}}}}, nil)
			chunk(object{}, "tool_calls")
		} else {
			chunk(object{"role": "assistant", "content": "Done."}, nil)
			chunk(object{}, "stop")
		}
		event(object{"id": id, "object": "chat.completion.chunk", "created": 1, "model": "stub", "choices": []object{}, "usage": object{"prompt_tokens": 1000, "completion_tokens": 100, "total_tokens": 1100}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	case strings.HasSuffix(r.URL.Path, "/responses"):
		item := object{"type": "message", "id": "msg_" + id, "role": "assistant", "status": "completed", "content": []object{{"type": "output_text", "text": "Done.", "annotations": []any{}}}}
		if name != "" {
			item = object{"type": "function_call", "id": "fc_" + id, "call_id": id, "name": name, "arguments": args, "status": "completed"}
			if program {
				run, _ := json.Marshal(object{"cmd": os.Getenv("STUB_COMMAND")})
				item = object{"type": "custom_tool_call", "id": "ctc_" + id, "call_id": id, "name": name, "input": "text(await tools.exec_command(" + string(run) + "))", "status": "completed"}
			}
		}
		resp := object{"id": "resp_" + id, "object": "response", "created_at": 1, "model": "stub", "status": "in_progress", "output": []any{}}
		event(object{"type": "response.created", "sequence_number": 0, "response": resp})
		event(object{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": item})
		event(object{"type": "response.output_item.done", "sequence_number": 2, "output_index": 0, "item": item})
		resp["status"], resp["output"] = "completed", []any{item}
		resp["usage"] = object{"input_tokens": 1000, "input_tokens_details": object{"cached_tokens": 0}, "output_tokens": 100, "output_tokens_details": object{"reasoning_tokens": 0}, "total_tokens": 1100}
		event(object{"type": "response.completed", "sequence_number": 3, "response": resp})
	case strings.HasSuffix(r.URL.Path, "/messages"), strings.HasSuffix(r.URL.Path, ":streamRawPredict"):
		event(object{"type": "message_start", "message": object{"id": id, "type": "message", "role": "assistant", "model": "stub", "content": []any{}, "stop_reason": nil, "usage": object{"input_tokens": 1000, "output_tokens": 1}}})
		block, delta, stop := object{"type": "text", "text": ""}, object{"type": "text_delta", "text": "Done."}, "end_turn"
		if name != "" {
			block, delta, stop = object{"type": "tool_use", "id": id, "name": name, "input": object{}}, object{"type": "input_json_delta", "partial_json": args}, "tool_use"
		}
		event(object{"type": "content_block_start", "index": 0, "content_block": block})
		event(object{"type": "content_block_delta", "index": 0, "delta": delta})
		event(object{"type": "content_block_stop", "index": 0})
		event(object{"type": "message_delta", "delta": object{"stop_reason": stop, "stop_sequence": nil}, "usage": object{"output_tokens": 100}})
		event(object{"type": "message_stop"})
	default:
		w.WriteHeader(404)
	}
}

// each calls f for every tool with its name and its parameters.
func each(in object, f func(name string, properties object)) {
	list, _ := in["tools"].([]any)
	for _, t := range list {
		t, _ := t.(object)
		if inner, ok := t["function"].(object); ok {
			t = inner
		}
		schema, ok := t["parameters"].(object)
		if !ok {
			schema, _ = t["input_schema"].(object)
		}
		name, _ := t["name"].(string)
		p, _ := schema["properties"].(object)
		f(name, p)
	}
}

func names(in object) []string {
	var out []string
	each(in, func(n string, _ object) { out = append(out, n) })
	return out
}

// tool finds the tool that runs a shell command, and the arguments for it.
func tool(in object) (name, args string) {
	command := os.Getenv("STUB_COMMAND")
	each(in, func(n string, p object) {
		if !slices.Contains([]string{"bash", "Bash", "shell", "shell_command", "exec_command", "local_shell"}, n) || name != "" {
			return
		}
		a := object{}
		if _, ok := p["cmd"]; ok {
			a["cmd"] = command
		} else if c, _ := p["command"].(object); c["type"] == "array" {
			a["command"] = []string{"sh", "-c", command}
		} else {
			a["command"] = command
		}
		if _, ok := p["description"]; ok {
			a["description"] = "Repair the program"
		}
		b, _ := json.Marshal(a)
		name, args = n, string(b)
	})
	return name, args
}

// codeMode reports whether Codex offers its Code Mode, as it does to each model of OpenAI that it knows:
// one tool that takes a program, which calls the shell. The list of tools is then a part of the input.
func codeMode(in object) bool {
	list, _ := in["input"].([]any)
	for _, x := range list {
		x, _ := x.(object)
		groups, _ := x["tools"].([]any)
		for _, g := range groups {
			g, _ := g.(object)
			all, _ := g["tools"].([]any)
			for _, t := range append(all, g) {
				if t, _ := t.(object); t["type"] == "custom" && t["name"] == "exec" {
					return true
				}
			}
		}
	}
	return false
}

// done reports whether the conversation holds the result of a tool.
func done(in object) bool {
	b, _ := json.Marshal([]any{in["messages"], in["input"]})
	s := string(b)
	return strings.Contains(s, `"role":"tool"`) || strings.Contains(s, `"function_call_output"`) || strings.Contains(s, `"custom_tool_call_output"`) || strings.Contains(s, `"tool_result"`)
}

// answer knows the given names and no others.
func answer(known []string) {
	c, err := net.ListenPacket("udp", ":53")
	if err != nil {
		panic(err)
	}
	b := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(b)
		if err != nil || n < 17 {
			continue
		}
		var labels []string
		end := 12
		for end < n && b[end] != 0 && end+1+int(b[end]) < n {
			labels = append(labels, string(b[end+1:end+1+int(b[end])]))
			end += 1 + int(b[end])
		}
		name := strings.Join(labels, ".")
		fmt.Println("asked:", name)
		if end += 5; end > n {
			continue
		}
		reply := append([]byte{}, b[:end]...)
		copy(reply[2:], []byte{0x81, 0x83, 0, 1, 0, 0, 0, 0, 0, 0}) // no such name
		for _, k := range known {
			host, ip, _ := strings.Cut(k, "=")
			if host != name {
				continue
			}
			reply[3] = 0x80
			if b[end-3] == 1 { // an IPv4 address was asked for
				reply[7] = 1
				reply = append(append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4), net.ParseIP(ip).To4()...)
			}
		}
		c.WriteTo(reply, from)
	}
}
