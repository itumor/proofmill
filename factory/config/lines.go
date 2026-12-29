package config

import (
	"bytes"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// write turns the changed doc into text. raw is the file that doc was read from. Only the lines of the
// entries that differ are new, and everything else stays byte for byte. Where that is not possible,
// the YAML library writes the whole file, which keeps the comments but not the blank lines.
func write(raw []byte, doc *yaml.Node) ([]byte, error) {
	if out, ok := rewrite(raw, doc); ok {
		return out, nil
	}
	return encode(doc)
}

func encode(n *yaml.Node) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	err := enc.Encode(n)
	return out.Bytes(), err
}

// edit puts text in the place of the lines from start up to end, counted from 0.
type edit struct {
	start, end int
	text       string
}

type editor struct {
	lines []string
	edits []edit
}

func rewrite(raw []byte, doc *yaml.Node) ([]byte, bool) {
	var was yaml.Node
	text := string(raw)
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	if yaml.Unmarshal(raw, &was) != nil || strings.ContainsAny(strings.ReplaceAll(text, "\r\n", "\n"), "\r\u0085\u2028\u2029\ufeff") { // YAML counts lines at these too
		return nil, false
	}
	open := !strings.HasSuffix(text, "\n") // the file has no line break at its end, and keeps none
	if open {
		text += eol
	}
	e := &editor{lines: strings.SplitAfter(text, "\n")}
	e.lines = e.lines[:len(e.lines)-1]
	if !e.block(was.Content[0], doc.Content[0], len(e.lines)) {
		return nil, false
	}
	slices.SortStableFunc(e.edits, func(a, b edit) int { return a.start - b.start })
	var out strings.Builder
	at := 0
	for _, x := range e.edits {
		if x.start < at {
			return nil, false
		}
		out.WriteString(strings.Join(e.lines[at:x.start], ""))
		out.WriteString(strings.ReplaceAll(x.text, "\n", eol))
		at = x.end
	}
	out.WriteString(strings.Join(e.lines[at:], ""))
	text = out.String()
	if open {
		text = strings.TrimSuffix(text, eol)
	}
	// The last word: the text means what the tree means, and no comment stands there twice.
	var got, want any
	if yaml.Unmarshal([]byte(text), &got) != nil || doc.Decode(&want) != nil || !equal(got, want) || remarks(text) > remarks(string(raw)) {
		return nil, false
	}
	return []byte(text), true
}

func remarks(text string) (n int) {
	for _, l := range strings.Split(text, "\n") {
		if comment(l) {
			n++
		}
	}
	return n
}

func comment(line string) bool { return strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") }

func indent(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

// entry is a key with its value, or an item of a list, for which key is nil.
type entry struct{ key, value *yaml.Node }

func entries(n *yaml.Node) (out []entry) {
	if n.Kind == yaml.SequenceNode {
		for _, v := range n.Content {
			out = append(out, entry{nil, v})
		}
		return out
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, entry{n.Content[i], n.Content[i+1]})
	}
	return out
}

// start is the node where the entry begins in the file. A new one has line 0.
func (e entry) start() *yaml.Node {
	if e.key != nil {
		return e.key
	}
	return e.value
}

// block compares a list or a map that has lines of its own, as it was and as it is, and collects the
// edits. limit is the line behind it. It returns false when only the entry around it can be written new.
func (e *editor) block(was, is *yaml.Node, limit int) bool {
	if was.Kind != is.Kind || was.Kind != yaml.MappingNode && was.Kind != yaml.SequenceNode || (was.Style|is.Style)&yaml.FlowStyle != 0 ||
		was.Anchor != is.Anchor || len(was.Content) == 0 || len(is.Content) == 0 {
		return false
	}
	before, now := entries(was), entries(is)
	column := was.Column - 1 // of the first key or of the dashes
	if was.Kind == yaml.MappingNode {
		column = before[0].key.Column - 1
	}
	next, last := 0, 0 // the place in now, and the line where a new entry goes
	var edits []edit
	for i, old := range before {
		from, to := old.start().Line-1, limit
		if i+1 < len(before) {
			to = before[i+1].start().Line - 1
		}
		if from < 0 || from >= to || to > len(e.lines) || len(e.lines[from]) < column {
			return false
		}
		// Before a key stand only spaces, or the dash of the item that it opens.
		lead := strings.Trim(e.lines[from][:column], " ")
		if was.Kind == yaml.SequenceNode && (lead != "" || !strings.HasPrefix(e.lines[from][column:], "-")) || was.Kind == yaml.MappingNode && (old.key.Column-1 != column || lead != "" && (lead != "-" || i > 0)) {
			return false
		}
		last = e.end(from, to, column, true)
		if next < len(now) && sameEntry(old, now[next]) {
			v := now[next]
			next++
			if same(old.value, v.value) {
				continue
			}
			n := len(e.edits)
			if e.block(old.value, v.value, to) {
				continue
			}
			e.edits = e.edits[:n]
			text, ok := render(v, column)
			if !ok {
				return false
			}
			end := e.end(from, to, column, old.value.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0)
			edits = append(edits, edit{from, end, e.lines[from][:column] + text})
			continue
		}
		if lead != "" {
			return false // the dash of the item would go too
		}
		for from > 0 && comment(e.lines[from-1]) && indent(e.lines[from-1]) == column {
			from-- // what is written right above an entry is about it
		}
		edits = append(edits, edit{from, last, ""})
	}
	for _, v := range now[next:] {
		if v.start().Line != 0 {
			return false // in another order
		}
		text, ok := render(v, column)
		if !ok {
			return false
		}
		edits = append(edits, edit{last, last, strings.Repeat(" ", column) + text})
	}
	e.edits = append(e.edits, edits...)
	return true
}

// end finds the line behind an entry, without the blank lines and the comments that follow it. With
// inside, a comment that stands deeper than the entry belongs to it.
func (e *editor) end(from, to, column int, inside bool) int {
	for to > from+1 {
		l := strings.TrimRight(e.lines[to-1], " \t\r\n")
		if l != "" && l != "---" && l != "..." && !(comment(l) && !(inside && indent(l) > column)) {
			break
		}
		to--
	}
	return to
}

// render writes one entry. Its first line has no spaces in front.
func render(v entry, column int) (string, bool) {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	bare := func(n *yaml.Node) *yaml.Node { // the comments around the entry stay in the file
		c := *n
		c.HeadComment, c.FootComment = "", ""
		return &c
	}
	if v.key != nil {
		n.Kind, n.Tag, n.Content = yaml.MappingNode, "!!map", []*yaml.Node{bare(v.key)}
	}
	n.Content = append(n.Content, bare(v.value))
	out, err := encode(n)
	if err != nil {
		return "", false
	}
	lines := strings.SplitAfter(string(out), "\n")
	for i := range lines {
		if i > 0 && strings.TrimSpace(lines[i]) != "" {
			lines[i] = strings.Repeat(" ", column) + lines[i]
		}
	}
	return strings.Join(lines, ""), true
}

// sameEntry reports whether two entries are one, before and after a change.
func sameEntry(was, is entry) bool {
	if was.key != nil {
		return was.key.Value == is.key.Value
	}
	return was.value.Line == is.value.Line && was.value.Column == is.value.Column
}

func same(a, b *yaml.Node) bool {
	return a.Kind == b.Kind && a.Value == b.Value && a.Anchor == b.Anchor && a.ShortTag() == b.ShortTag() && slices.EqualFunc(a.Content, b.Content, same)
}
