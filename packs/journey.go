package packs

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Journey is a way through the pages of a site, from .proofmill/browser/*.json in the base commit.
// A person writes and merges it. node/browser.py runs it and has the same rules.
type Journey struct {
	Name  string
	Files []string // the journey runs when the change touches one of them
	Start string   // a path on the served site
	Steps []JourneyStep
}

// JourneyStep is one thing to do. Value is a path for "go to", a selector for "click" and "fill",
// and the text for "expect text". With is what "fill" types.
type JourneyStep struct {
	Kind, Value, With string
}

var (
	journeyFields = []string{"name", "files", "start", "steps"}
	journeySteps  = []string{"go to", "click", "fill", "expect text"}
	// No second slash, no backslash and no control character: a browser could read another host in it.
	onSite = regexp.MustCompile(`^/([^/\\\x00-\x1f\x7f][^\\\x00-\x1f\x7f]*)?$`)
)

// ParseJourney reads a journey file and refuses fields and step kinds it does not know.
func ParseJourney(b []byte) (Journey, error) {
	var j Journey
	if !utf8.Valid(b) {
		return j, fmt.Errorf("the journey is not UTF-8")
	}
	// Not into a struct: encoding/json would take "Name" for "name" and null for an empty text.
	var root map[string]any
	if err := json.Unmarshal(b, &root); err != nil {
		return j, fmt.Errorf("the journey is not valid JSON: %w", err)
	}
	if f := unknown(root, journeyFields); f != "" {
		return j, fmt.Errorf("unknown field %q", f)
	}
	j.Name, _ = root["name"].(string)
	if !plain.MatchString(j.Name) {
		return j, fmt.Errorf("name needs small letters, digits and hyphens")
	}
	files, _ := root["files"].([]any)
	if len(files) == 0 {
		return j, fmt.Errorf("files is empty")
	}
	for _, v := range files {
		f, _ := v.(string)
		if strings.TrimSpace(f) == "" || strings.HasPrefix(f, "/") || strings.HasPrefix(f, "./") || strings.HasSuffix(f, "/") || strings.Contains(f, "*") {
			return j, fmt.Errorf("files needs whole paths from the root of the repo, without a pattern")
		}
		j.Files = append(j.Files, f)
	}
	j.Start, _ = root["start"].(string)
	if !onSite.MatchString(j.Start) {
		return j, fmt.Errorf("start is not a path on the site, such as /login.html")
	}
	steps, _ := root["steps"].([]any)
	if len(steps) == 0 {
		return j, fmt.Errorf("steps is empty")
	}
	for i, v := range steps {
		s, err := parseStep(v)
		if err != nil {
			return j, fmt.Errorf("step %d: %w", i+1, err)
		}
		j.Steps = append(j.Steps, s)
	}
	return j, nil
}

func parseStep(v any) (JourneyStep, error) {
	var s JourneyStep
	m, ok := v.(map[string]any)
	if !ok {
		return s, fmt.Errorf("it is not an object")
	}
	if k := unknown(m, append([]string{"with"}, journeySteps...)); k != "" {
		return s, fmt.Errorf("unknown step kind %q", k)
	}
	for _, k := range journeySteps {
		if _, ok := m[k]; !ok {
			continue
		}
		if s.Kind != "" {
			return s, fmt.Errorf("it needs one step kind, not %q and %q", s.Kind, k)
		}
		s.Kind = k
	}
	if s.Kind == "" {
		return s, fmt.Errorf("it needs a step kind")
	}
	if s.Value, _ = m[s.Kind].(string); strings.TrimSpace(s.Value) == "" {
		return s, fmt.Errorf("%s needs a text", s.Kind)
	}
	if s.Kind == "go to" && !onSite.MatchString(s.Value) {
		return s, fmt.Errorf("go to needs a path on the site, such as /login.html")
	}
	with, has := m["with"]
	s.With, ok = with.(string)
	if has != (s.Kind == "fill") || has && !ok {
		return s, fmt.Errorf("fill needs a text in with, and no other step has it")
	}
	return s, nil
}

// unknown returns the first key of m, in order, that is not in known.
func unknown(m map[string]any, known []string) string {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(known, k) {
			return k
		}
	}
	return ""
}
