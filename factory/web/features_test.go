package web

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/config"
)

// featureLine finds the row of an entry on the page Setup.
func featureLine(t *testing.T, page, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `<tr><th scope="row">`+html.EscapeString(name)+`</th>`)
	line, _, end := strings.Cut(rest, "</tr>")
	if !ok || !end {
		t.Fatalf("the page has no entry %q", name)
	}
	return line
}

func TestSetupListsEveryFeature(t *testing.T) {
	p := newPanel(t)
	c := p.s.env.Config
	project := func(name string) (r config.Route) {
		r.Name, r.From.Connection, r.To.Connection, r.To.Repos = name, "code", "code", []string{"acme/" + name}
		return r
	}
	c.Connections = map[string]config.Connection{"code": {Type: "github"}}
	c.Routes = []config.Route{project("Alpha"), project("Beta")}
	c.Routes[1].ResolveConflicts = true
	c.Features["tests"] = config.Feature{On: true, Settings: map[string]any{"on": true, "flaky": true}}
	c.Features["memory"] = config.Feature{Settings: map[string]any{"on": false, "learn": true, "token": "SECRET"}}
	c.Features["after_merge"] = config.Feature{On: true}
	vera, _, _ := p.login("vera@example.com", nil, nil)
	show := func() string {
		t.Helper()
		code, page := p.get(vera, "/setup")
		if code != 200 || strings.Contains(page, "SECRET") {
			t.Fatal(code, page)
		}
		return page
	}
	has := func(page, name string, want ...string) {
		t.Helper()
		line := featureLine(t, page, name)
		for _, s := range want {
			if !strings.Contains(line, s) {
				t.Errorf("%s: %q is not in %s", name, s, line)
			}
		}
	}
	page := show()

	at := 0
	for _, name := range []string{"From ticket to request", "Goes on without a person", "Proves and watches"} {
		i := strings.Index(page[at:], ">"+name+"</h3>")
		if i < 0 {
			t.Fatalf("no heading %q in its place", name)
		}
		at += i
	}
	_, list, _ := strings.Cut(page, `<details id="features"`)
	list, _, _ = strings.Cut(list, "</details>")
	n := strings.Count(list, `<th scope="row">`)
	if n != len(entries) || n <= len(config.Ports) || !strings.Contains(list, "<summary>Features ("+strconv.Itoa(n)+")</summary>") {
		t.Errorf("%d rows for %d entries, or another number in the title", n, len(entries))
	}
	var blocks []string
	for _, e := range entries {
		if port, _ := e.port(); e.Group == toRequest {
			blocks = append(blocks, port)
		}
	}
	if !slices.Equal(blocks, config.Ports) {
		t.Errorf("the first group is %v", blocks)
	}

	has(page, "Solves merge conflicts", "<td>on</td>", "<td>Beta</td>") // one of two projects, and only that one
	has(page, "Closes the ticket after the merge", "<td>on</td>", "<td>Alpha, Beta</td>")
	has(page, "Merges alone", "<td>off</td>", "a person merges", `href="/setup/automation?n=0"`)
	has(page, "Stops a writer that repeats itself", "<td>off</td>", "Ends a job", `href="https://github.com/itumor/proofmill/blob/main/docs/factory/run/README.md#stop-a-repeated-patch"`)
	has(page, "Finds flaky tests", "<td>on</td>", "the whole factory")
	has(page, "Runs tests and the CI", "<td>on</td>", "<td>builtin</td>")
	has(page, "Drafts lessons by itself", "<td>off</td>") // memory is off, and learn with it
	has(page, "Updates itself", "<td>set up outside the panel</td>", "guides/self-update.md")

	// Auto mode turns the single switches on, and a project that only asks for the dark does not have it.
	c.Routes[0].AutoMode, c.Routes[1].ResolveConflicts, c.Routes[1].Mode = true, false, "dark"
	page = show()
	for _, name := range []string{"Auto mode", "Solves merge conflicts", "Repairs the target branch", "Merges alone"} {
		has(page, name, "<td>on</td>", "<td>Alpha</td>")
	}
	has(page, "Dark mode", "<td>off</td>")
	for _, name := range []string{"Stops a writer that repeats itself", "Waits for an overlapping request", "Runs the scenarios of the repo"} {
		has(page, name, "<td>on</td>", "<td>Beta</td>")
	}
	has(page, "Pauses after many failures", "<td>on</td>", "the whole factory")
	c.Routes[1].Dark = true
	c.Features["after_merge"] = config.Feature{}
	page = show()
	has(page, "Dark mode", "<td>on</td>", "<td>Beta</td>")
	has(page, "Merges alone", "<td>on</td>", "<td>Alpha, Beta</td>")
	has(page, "Auto mode", "<td>Alpha</td>")
	has(page, "Repairs the target branch", "<td>off</td>") // nobody looks after the merge

	c.Routes = nil
	has(show(), "Merges alone", "<td>off</td>", guides+"govern/README.md#autonomy") // the page Automation needs a project

	for _, e := range entries {
		if e.Off == "" || !slices.Contains(featureGroups, e.Group) {
			t.Errorf("%s has no text or no group", e.Name)
		}
		file, anchor, _ := strings.Cut(e.Guide, "#")
		text, err := os.ReadFile(filepath.Join("../../docs/factory", file))
		if err != nil {
			t.Errorf("%s: %v", e.Name, err)
		} else if anchor != "" && !slices.Contains(anchors(string(text)), anchor) {
			t.Errorf("%s: %s has no heading #%s", e.Name, file, anchor)
		}
	}
}

// anchors returns the names under which a forge links to the headings of a document.
func anchors(text string) (out []string) {
	for _, m := range regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllStringSubmatch(text, -1) {
		name := regexp.MustCompile(`[^a-z0-9_ -]`).ReplaceAllString(strings.ToLower(m[1]), "")
		out = append(out, strings.ReplaceAll(name, " ", "-"))
	}
	return out
}

// schemaPaths walks a part of the schema and notes the path of each setting, and whether it is a switch.
func schemaPaths(t *testing.T, at string, part any, found map[string]bool) {
	t.Helper()
	node, ok := part.(map[string]any)
	if !ok {
		return // additionalProperties: false
	}
	if _, ok := node["$ref"]; ok {
		t.Fatalf("%s has a $ref, which this test cannot follow yet", at)
	}
	kinds, _ := node["type"].([]any)
	values, _ := node["enum"].([]any)
	_, fixed := node["const"].(bool)
	found[at] = found[at] || node["type"] == "boolean" || slices.Contains(kinds, any("boolean")) || slices.Contains(values, any(true)) || slices.Contains(values, any(false)) || fixed
	for _, key := range []string{"properties", "patternProperties"} {
		children, _ := node[key].(map[string]any)
		for name, child := range children {
			if key == "patternProperties" {
				name = "<name>"
			}
			schemaPaths(t, strings.TrimPrefix(at+"."+name, "."), child, found)
		}
	}
	schemaPaths(t, strings.TrimPrefix(at+".<name>", "."), node["additionalProperties"], found)
	schemaPaths(t, at+"[]", node["items"], found)
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		choices, _ := node[key].([]any)
		for _, choice := range choices {
			schemaPaths(t, at, choice, found)
		}
	}
	for _, key := range []string{"if", "then", "else"} {
		schemaPaths(t, at, node[key], found)
	}
}

func TestEverySwitchHasAnEntry(t *testing.T) {
	var schema any
	if err := json.Unmarshal(proofmill.ConfigSchema, &schema); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	schemaPaths(t, "", schema, found)
	listed := map[string]bool{}
	for _, e := range entries {
		if _, ok := found[e.Setting]; !ok {
			t.Errorf("the entry %q names %q, which is no setting", e.Name, e.Setting)
		}
		if listed[e.Setting] {
			t.Errorf("%s has two entries", e.Setting)
		}
		listed[e.Setting] = true
	}
	for path, why := range noEntry {
		if !found[path] || why == "" || listed[path] {
			t.Errorf("the exception %q is no switch, has no reason, or has an entry too", path)
		}
	}
	switches := 0
	for path, is := range found {
		if !is {
			continue
		}
		switches++
		if !listed[path] && noEntry[path] == "" {
			t.Errorf("%s can be true or false, but has no entry in features.go: add one, or an exception with its reason", path)
		}
	}
	if switches < 30 {
		t.Errorf("control: only %d switches found in the schema", switches)
	}
}

func TestFeaturesFitANarrowPage(t *testing.T) {
	p := newPanel(t)
	vera, _, _ := p.login("vera@example.com", nil, nil)
	_, page := p.get(vera, "/setup")
	_, list, _ := strings.Cut(page, `<details id="features"`)
	list, _, _ = strings.Cut(list, "</details>")
	heads := regexp.MustCompile(`(?s)<thead>.*?</thead>`).FindAllString(list, -1)
	if len(heads) != len(featureGroups) {
		t.Fatalf("%d tables for %d groups", len(heads), len(featureGroups))
	}
	for _, row := range append(heads, regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(list, -1)...) {
		if n := strings.Count(row, "<th ") + strings.Count(row, "<td"); n > 3 {
			t.Errorf("%d columns: %s", n, row)
		}
	}
	b, err := embedded.ReadFile("style.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	for _, rule := range []string{`(?m)^body \{[^}]*overflow-wrap: anywhere`, `(?m)^[^{}@]*\.setup table[^{}]*\{[^}]*width: 100%`} {
		if !regexp.MustCompile(rule).MatchString(css) {
			t.Errorf("the style has no rule %s", rule)
		}
	}
	narrow := false
	for _, part := range strings.Split(css, "@media ")[1:] {
		if strings.HasPrefix(part, "(max-width: 38rem)") {
			part, _, _ = strings.Cut(part, "\n}")
			narrow = narrow || regexp.MustCompile(`\.setup table[^{}]*\{[^}]*table-layout: fixed`).MatchString(part)
		}
	}
	if !narrow {
		t.Error("below 38rem the tables of the setup do not keep to the width of the page")
	}
}
