package autonomy

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// This file knows one change that the patterns in class.go call risky and that is not: a schema that only gets new
// settings which are off. The removal of a temporary folder is not among them. Lines of a diff do not prove which
// folder a variable holds, so it waits for a person like every other removal.

var schemaFile = regexp.MustCompile(`\.schema\.json$`)

// keywords have an object as their value too, but they change what a schema allows and are no settings.
var keywords = []string{"$defs", "additionalItems", "additionalProperties", "allOf", "anyOf", "const", "contains", "default", "definitions", "dependencies",
	"dependentRequired", "dependentSchemas", "else", "if", "items", "not", "oneOf", "patternProperties", "prefixItems", "properties",
	"propertyNames", "then", "unevaluatedItems", "unevaluatedProperties"}

// onlyNewSettings reports whether the hunks of one schema only add whole settings, each of which is off or
// empty when nobody sets it. lines are those of all hunks, with their marks.
func onlyNewSettings(lines []string) bool {
	found := false
	for i := 0; i < len(lines); {
		if !strings.HasPrefix(lines[i], "+") && !strings.HasPrefix(lines[i], "-") {
			i++
			continue
		}
		var gone, more []string
		for ; i < len(lines) && (strings.HasPrefix(lines[i], "+") || strings.HasPrefix(lines[i], "-")); i++ {
			if text := strings.TrimSpace(lines[i][1:]); lines[i][0] == '-' {
				gone = append(gone, text)
			} else {
				more = append(more, text)
			}
		}
		// The setting before a new last one gets a comma.
		if len(gone) == 1 && len(more) > 0 && more[0] == gone[0]+"," {
			gone, more = nil, more[1:]
		}
		if len(gone) > 0 || !settings(strings.Join(more, "\n")) {
			return false
		}
		found = true
	}
	return found
}

// settings reports whether text is one or more whole settings that are off.
func settings(text string) bool {
	// git may show the end of the setting before instead of the end of the new one.
	if rest, ok := strings.CutPrefix(text, "},"); ok {
		text = rest + "}"
	}
	raw := []byte("{" + strings.TrimSuffix(strings.TrimSpace(text), ",") + "}")
	var all map[string]map[string]any
	if json.Unmarshal(raw, &all) != nil || len(all) == 0 {
		return false
	}
	for name, setting := range all {
		if slices.Contains(keywords, name) || !describes(setting) || !isOff(setting) {
			return false
		}
	}
	return true
}

// describes reports whether setting says which values it takes. An object that does not may be a part of a
// default further up, which the hunk does not show, and then it turns something on.
func describes(setting map[string]any) bool {
	for _, k := range []string{"$ref", "anyOf", "enum", "oneOf", "properties", "type"} {
		if _, ok := setting[k]; ok {
			return true
		}
	}
	return false
}

// isOff reports whether no default below v turns something on, and nothing in it accepts unknown settings.
func isOff(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for name, x := range v {
			if name == "default" && !empty(x) || name == "additionalProperties" && (x == true || reflect.DeepEqual(x, map[string]any{})) || !isOff(x) {
				return false
			}
		}
	case []any:
		return !slices.ContainsFunc(v, func(x any) bool { return !isOff(x) })
	}
	return true
}

func empty(v any) bool {
	switch v := v.(type) {
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return v == nil || v == false || v == "" || v == 0.0
}
