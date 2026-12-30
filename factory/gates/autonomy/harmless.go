package autonomy

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// This file knows two changes that the patterns in class.go call risky and that are not: a Go function that
// removes the temporary folder it made itself, and a schema that only gets new settings which are off.

var (
	goFunc  = regexp.MustCompile(`^func\b`)
	tempDir = regexp.MustCompile(`^\s*(\w+)(?:, \w+)? := (?:os\.MkdirTemp\(.*|(?:t|b|f|tb)\.TempDir\(\))$`) // os.TempDir is the folder of everybody
	// Everything left of the last sign that assigns, also += and an assignment with a dot or an index beside it.
	// The signs that compare are no assignment.
	goAssign = regexp.MustCompile(`^(.*[^=!<>])=(?:[^=]|$)`)
	goNames  = regexp.MustCompile(`^\s*\w+,$|^\s*var\s.*`) // another variable with the same name
	goTakes  = regexp.MustCompile(`\bfunc\(\s*([^)\s]|$)`) // a function inside the function, whose parameters may have the same names
	goText   = regexp.MustCompile("/\\*|\\*/|`")           // the start or the end of a comment or a text of several lines, which is no code
	goRemove = regexp.MustCompile(`^\s*(?:defer )?os\.RemoveAll\((\w+)\)$`)
	word     = regexp.MustCompile(`\w+`)
)

// temps follows the lines of a hunk of a Go file and knows the variables that hold a temporary folder, each with
// the depth of the block that made it.
// ponytail: it reads lines and no syntax. What it does not understand stays an alarm.
type temps map[string]int

// cleans reports whether line, without its mark, only removes a temporary folder that the same function made
// further up in the same hunk. The folder is then new, so nothing that existed before can be lost. Only in the
// file of a test is TempDir the one of the package testing. Another one may return a folder with data.
func (t temps) cleans(line string, test bool) bool {
	if goFunc.MatchString(line) || goTakes.MatchString(line) || goText.MatchString(line) || strings.HasPrefix(line, "}") {
		clear(t)
	}
	depth := len(line) - len(strings.TrimLeft(line, "\t"))
	if strings.TrimSpace(line) != "" {
		for name, made := range t { // the block is over, and the name may mean another folder again
			if depth < made {
				delete(t, name)
			}
		}
	}
	if m := goRemove.FindStringSubmatch(line); m != nil {
		_, ok := t[m[1]]
		return ok
	}
	left := goNames.FindString(line)
	if m := goAssign.FindStringSubmatch(line); m != nil {
		left += " " + m[1]
	}
	for _, name := range word.FindAllString(left, -1) {
		delete(t, name)
	}
	for name := range t { // somebody else may change it through its address
		if strings.Contains(line, "&"+name) || strings.Contains(line, "&("+name) {
			delete(t, name)
		}
	}
	if m := tempDir.FindStringSubmatch(line); m != nil && (test || strings.Contains(line, "os.MkdirTemp(")) {
		t[m[1]] = depth
	}
	return false
}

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
