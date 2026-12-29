package intake

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
)

// at is a moment of one day, so that a case can be read as a story.
func at(clock string) string { return "2026-01-02T" + clock + ":00Z" }

func TestOrigin(t *testing.T) {
	github := func(author, edits, renames, labels string) map[string]string {
		return map[string]string{"/graphql": `{"data":{"repository":{"issue":{"title":"T","body":"B","createdAt":"` + at("10:00") + `","author":` + author + `,"edits":` + edits + `,"renames":` + renames + `,"labels":` + labels + `}}}}`}
	}
	none := `{"totalCount":0,"nodes":[]}`
	edit := func(clock, who string) string {
		return `{"totalCount":2,"nodes":[{"editedAt":"` + at("10:00") + `","editor":{"login":"ann"}},{"editedAt":"` + at(clock) + `","editor":` + who + `}]}`
	}
	label := func(name string, clocks ...string) string {
		var nodes []string
		for _, c := range clocks {
			nodes = append(nodes, `{"createdAt":"`+at(c)+`","actor":{"login":"ann"},"label":{"name":"`+name+`"}}`)
		}
		return `{"totalCount":1,"nodes":[` + strings.Join(nodes, ",") + `]}`
	}
	two := func(first, second string) string {
		one := `{"createdAt":"%s","actor":{"login":"%s"},"label":{"name":"%s"}}`
		return `{"totalCount":2,"nodes":[` + fmt.Sprintf(one, at("11:00"), first, "Factory") + "," + fmt.Sprintf(one, at("12:00"), second, "shop") + `]}`
	}
	ann, eve := `{"login":"ann"}`, `{"login":"eve"}`
	gitlab := func(notes string) map[string]string {
		return map[string]string{"/api/v4/projects/a%2Fb/issues/7": `{"title":"T","description":"B","author":{"username":"ann"}}`,
			"/api/v4/projects/a%2Fb/issues/7/resource_label_events": `[{"action":"add","user":{"username":"ann"},"created_at":"` + at("11:00") + `","label":{"name":"factory"}},{"action":"remove","created_at":"` + at("13:00") + `","label":{"name":"factory"}}]`,
			"/api/v4/projects/a%2Fb/issues/7/notes":                 `[` + notes + `]`}
	}
	note := func(clock, body string) string {
		return `{"system":true,"body":"` + body + `","author":{"username":"eve"},"created_at":"` + at(clock) + `"}`
	}
	gitea := func(updated, events, teams string) map[string]string {
		out := map[string]string{"/api/v1/repos/a/b/issues/7": `{"title":"T","body":"B","user":{"login":"ann"},"updated_at":"` + at(updated) + `"}`,
			"/api/v1/repos/a/b/issues/7/timeline": `[` + events + `]`}
		if teams != "" {
			out["/api/v1/repos/a/b/teams"] = teams
		}
		return out
	}
	labeled := `{"type":"label","body":"1","user":{"login":"ann"},"label":{"name":"factory"},"created_at":"` + at("11:00") + `"}`
	for name, c := range map[string]struct {
		kind    string
		answers map[string]string
		people  string
		why     string // "" when the text is proven
	}{
		"github":                         {"github", github(ann, none, none, label("factory", "11:00")), "ann", ""},
		"github, edited before":          {"github", github(ann, edit("10:30", eve), none, label("factory", "11:00")), "ann eve", ""},
		"github, edited after":           {"github", github(ann, edit("11:30", eve), none, label("factory", "11:00")), "ann eve", "after the label"},
		"github, in the same second":     {"github", github(ann, edit("11:00", eve), none, label("factory", "11:00")), "ann eve", "after the label"},
		"github, a new title after":      {"github", github(ann, none, `{"totalCount":1,"nodes":[{"createdAt":"`+at("12:00")+`","actor":`+eve+`}]}`, label("factory", "11:00")), "ann eve", "after the label"},
		"github, the label came again":   {"github", github(ann, edit("11:30", eve), none, label("factory", "11:00", "12:00")), "ann eve", ""},
		"github, a label by another":     {"github", github(ann, none, none, strings.ReplaceAll(label("factory", "11:00"), "ann", "eve")), "ann eve", ""},
		"gitea, a label by another":      {"gitea", gitea("11:00", strings.ReplaceAll(labeled, "ann", "eve"), ""), "ann eve", ""},
		"gitea, a team without rights":   {"gitea", gitea("11:00", labeled, `[{"name":"old"}]`), "ann", "does not say what the team old may do"},
		"github, another label":          {"github", github(ann, none, none, label("bug", "11:00")), "ann", "when the label"},
		"github, an editor who is gone":  {"github", github(ann, edit("10:30", "null"), none, label("factory", "11:00")), "ann ", "does not name everybody"},
		"github, an author who is gone":  {"github", github("null", none, none, label("factory", "11:00")), " ann", "does not name everybody"},
		"github, too many edits":         {"github", github(ann, `{"totalCount":101,"nodes":[]}`, none, label("factory", "11:00")), "ann", "too often"},
		"github, no answer":              {"github", map[string]string{}, "", "404"},
		"gitlab":                         {"gitlab", gitlab(""), "ann", ""},
		"gitlab, edited before":          {"gitlab", gitlab(note("10:30", "changed the description")), "ann eve", ""},
		"gitlab, edited after":           {"gitlab", gitlab(note("11:30", "changed title from **a** to **b**")), "ann eve", "after the label"},
		"gitlab, a tick after":           {"gitlab", gitlab(note("11:30", "marked the checklist item **x** as completed")), "ann eve", "after the label"},
		"gitlab, too much history":       {"gitlab", gitlab(strings.TrimSuffix(strings.Repeat(note("10:30", "x")+",", 100), ",")), "ann", "too much history"},
		"gitea":                          {"gitea", gitea("11:00", labeled, ""), "ann", ""},
		"gitea, something after":         {"gitea", gitea("11:01", labeled, ""), "ann", "something happened"},
		"gitea, a new title before":      {"gitea", gitea("11:00", `{"type":"change_title","user":{"login":"eve"},"created_at":"`+at("10:30")+`"},`+labeled, ""), "ann eve", ""},
		"gitea, the label is gone":       {"gitea", gitea("11:00", `{"type":"label","body":"","label":{"name":"factory"},"created_at":"`+at("11:00")+`"}`, ""), "ann", "when the label"},
		"gitea, a team that may do both": {"gitea", gitea("11:00", labeled, `[{"name":"dev","units_map":{"repo.code":"write","repo.issues":"write"}}]`), "ann", ""},
		"gitea, a team for tickets only": {"gitea", gitea("11:00", labeled, `[{"name":"support","units_map":{"repo.code":"read","repo.issues":"write"}}]`), "ann", "team support"},
		"github, two labels":             {"github, shop", github(ann, none, none, two("ann", "ann")), "ann", ""},
		"github, the last by another":    {"github, shop", github(ann, none, none, two("ann", "eve")), "ann eve", ""},
		"github, the first by another":   {"github, shop", github(ann, none, none, two("eve", "ann")), "ann eve", ""},
		"github, changed between them":   {"github, shop", github(ann, edit("11:30", eve), none, two("ann", "ann")), "ann eve", ""},
		"github, changed after both":     {"github, shop", github(ann, edit("12:30", eve), none, two("ann", "ann")), "ann eve", "after the label"},
		"github, one label is unknown":   {"github, shop", github(ann, none, none, label("factory", "11:00")), "ann", "when the label shop was set"},
		"github, both in one second":     {"github", github(ann, none, none, strings.Replace(label("factory", "11:00", "11:00"), "ann", "eve", 1)), "ann eve", ""},
		"jira":                           {"jira", map[string]string{}, "", "does not know who may write"},
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a, ok := c.answers[r.URL.EscapedPath()]
				switch {
				case strings.HasSuffix(r.URL.Path, "/teams") && !ok:
					w.WriteHeader(http.StatusMethodNotAllowed)
				case !ok:
					http.NotFound(w, r)
				case r.URL.Query().Get("page") > "1":
					fmt.Fprint(w, "[]")
				default:
					fmt.Fprint(w, a)
				}
			}))
			defer s.Close()
			kind, more, _ := strings.Cut(c.kind, ", ")
			c.kind = kind
			tr := &tracker{conn: config.Connection{Type: c.kind, URL: s.URL}, endpoint: s.URL, project: "a/b", repos: []string{"a/b"}, token: "x", status: map[string]string{"todo": "factory"}}
			if more != "" {
				tr.labels = []string{more}
			}
			o := tr.origin(t.Context(), "7", contract.Ticket{Title: "T", Body: "B\r\n"})
			if o.Why == "" != (c.why == "") || !strings.Contains(o.Why, c.why) || !slices.Equal(o.People, strings.Split(c.people, " ")) {
				t.Errorf("%q %q", o.People, o.Why)
			}
			if c.why == "" {
				if other := tr.origin(t.Context(), "7", contract.Ticket{Title: "T", Body: "what the job read"}); other.Why == "" {
					t.Error("the job read another text, and nobody noticed")
				}
				if now, err := tr.TextNow(t.Context(), contract.Ticket{Key: "a-b-7"}); c.kind != "github" && (err != nil || now != o.Text) {
					t.Error("the text of now:", err)
				}
			}
		})
	}
}
