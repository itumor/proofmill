package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const defsPrefix = "#/$defs/"

// schema holds the keywords that can carry a required property or an enum
// value. The conditions "if" and "not" are left out, because what they list is
// not what the schema accepts.
type schema struct {
	Ref                  string            `json:"$ref"`
	Defs                 map[string]schema `json:"$defs"`
	Required             []string          `json:"required"`
	Enum                 []json.RawMessage `json:"enum"`
	Const                json.RawMessage   `json:"const"`
	Properties           map[string]schema `json:"properties"`
	PatternProperties    map[string]schema `json:"patternProperties"`
	AdditionalProperties *schema           `json:"additionalProperties"`
	PropertyNames        *schema           `json:"propertyNames"`
	DependentSchemas     map[string]schema `json:"dependentSchemas"`
	PrefixItems          []schema          `json:"prefixItems"`
	Items                *schema           `json:"items"`
	Contains             *schema           `json:"contains"`
	AllOf                []schema          `json:"allOf"`
	AnyOf                []schema          `json:"anyOf"`
	OneOf                []schema          `json:"oneOf"`
	Then                 *schema           `json:"then"`
	Else                 *schema           `json:"else"`

	// refusesAll marks the schema false.
	refusesAll bool
}

// UnmarshalJSON accepts an object or a boolean, the two forms of a schema.
func (s *schema) UnmarshalJSON(data []byte) error {
	switch data = bytes.TrimSpace(data); {
	case bytes.Equal(data, []byte("true")):
		*s = schema{}
		return nil
	case bytes.Equal(data, []byte("false")):
		*s = schema{refusesAll: true}
		return nil
	case !bytes.HasPrefix(data, []byte("{")):
		return errors.New("a schema must be an object or a boolean")
	}
	type plain schema
	return json.Unmarshal(data, (*plain)(s))
}

// contents is what a schema lists, by the path of the value it describes.
// Branches that describe the same value share its path, so moving a keyword
// from one branch to another is no difference.
type contents struct {
	declared map[string]bool
	required map[string]bool
	// enums and consts map a path to its values in JSON. They are apart because
	// a const can keep an old enum value, but a lost const is no finding.
	enums  map[string]map[string]bool
	consts map[string]map[string]bool
}

type collector struct {
	contents
	root schema
	// active holds the references being followed, so a recursive one ends.
	active   map[string]bool
	followed map[string]bool
}

// collect walks root, and then each definition that no reference reached.
func collect(root schema) (contents, error) {
	c := collector{
		contents: contents{
			declared: make(map[string]bool),
			required: make(map[string]bool),
			enums:    make(map[string]map[string]bool),
			consts:   make(map[string]map[string]bool),
		},
		root:     root,
		active:   make(map[string]bool),
		followed: make(map[string]bool),
	}
	if err := c.walk("", root); err != nil {
		return contents{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(root.Defs)) {
		if c.followed[name] {
			continue
		}
		if err := c.walk("$defs."+name, root.Defs[name]); err != nil {
			return contents{}, err
		}
	}
	return c.contents, nil
}

func (c *collector) walk(path string, s schema) error {
	for _, name := range s.Required {
		c.required[join(path, name)] = true
	}
	for _, v := range s.Enum {
		if err := addValue(c.enums, path, v); err != nil {
			return err
		}
	}
	if s.Const != nil {
		if err := addValue(c.consts, path, s.Const); err != nil {
			return err
		}
	}
	if err := c.follow(path, s.Ref); err != nil {
		return err
	}

	for name, sub := range s.Properties {
		if sub.refusesAll {
			continue
		}
		c.declared[join(path, name)] = true
		if err := c.walk(join(path, name), sub); err != nil {
			return err
		}
	}
	for pattern, sub := range s.PatternProperties {
		if err := c.walk(join(path, "/"+pattern+"/"), sub); err != nil {
			return err
		}
	}
	for i, sub := range s.PrefixItems {
		if err := c.walk(fmt.Sprintf("%s[%d]", path, i), sub); err != nil {
			return err
		}
	}
	for _, sub := range s.DependentSchemas {
		if err := c.walk(path, sub); err != nil {
			return err
		}
	}
	for _, sub := range slices.Concat(s.AllOf, s.AnyOf, s.OneOf) {
		if err := c.walk(path, sub); err != nil {
			return err
		}
	}
	for _, child := range []struct {
		path string
		sub  *schema
	}{
		{join(path, "*"), s.AdditionalProperties},
		{join(path, "<name>"), s.PropertyNames},
		{path + "[]", s.Items},
		{path + "[]", s.Contains},
		{path, s.Then},
		{path, s.Else},
	} {
		if child.sub == nil {
			continue
		}
		if err := c.walk(child.path, *child.sub); err != nil {
			return err
		}
	}
	return nil
}

// follow walks the target of ref at path. A reference it cannot resolve is an
// error, because skipping it would hide what the target lists.
func (c *collector) follow(path, ref string) error {
	if ref == "" || c.active[ref] {
		return nil
	}
	target := c.root
	if ref != "#" {
		name, local := strings.CutPrefix(ref, defsPrefix)
		name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
		def, ok := c.root.Defs[name]
		if !local || !ok {
			return fmt.Errorf("cannot resolve the reference %q", ref)
		}
		c.followed[name] = true
		target = def
	}
	c.active[ref] = true
	defer delete(c.active, ref)
	return c.walk(path, target)
}

// addValue stores raw in one spelling, so that spacing and the order of keys
// make no difference.
func addValue(values map[string]map[string]bool, path string, raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("decode a value of %s: %w", display(path), err)
	}
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode a value of %s: %w", display(path), err)
	}
	if values[path] == nil {
		values[path] = make(map[string]bool)
	}
	values[path][strings.TrimSpace(text.String())] = true
	return nil
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

func display(path string) string {
	if path == "" {
		return "(root)"
	}
	return path
}
