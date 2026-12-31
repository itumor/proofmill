package checks

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

// session keeps the files of each run of the reviewer.
type session struct {
	*stub
	files []map[string]string
}

func (s *session) Run(ctx context.Context, r ports.Run) (ports.Outcome, error) {
	o, err := s.stub.Run(ctx, r)
	s.files = append(s.files, s.stub.files)
	return o, err
}

func TestReviewAfterASolvedConflict(t *testing.T) {
	const right, wrong = `{"answers":[{"claim":1,"right":true}]}`, `{"answers":[{"claim":1,"right":false}]}`
	approved := func() *ports.Approved {
		return &ports.Approved{Patch: []byte("+THE APPROVED CHANGE\n"), Findings: "minor a.go:1: THE EARLIER FINDING", Different: []byte("+WHAT IS DIFFERENT\n"),
			Conflict: []string{"docs/architecture.md"}, Target: []string{"other.go"}}
	}
	run := func(t *testing.T, a *ports.Approved, settings map[string]any, answers ...string) (contract.Evidence, *session, contract.Usage) {
		t.Helper()
		env := reviewEnv(true)
		env.Settings = settings
		s := &session{stub: &stub{answers: answers, model: "m2"}}
		ev, used, err := review{env: env}.Check(t.Context(), ports.CheckIn{Ticket: contract.Ticket{Key: "T-1", Title: "t", Author: "a", URL: "u"}, Patch: []byte(changedA),
			WriterModel: "m1", Sandbox: s, Models: s, Approved: a})
		if err != nil {
			t.Fatal(err)
		}
		return ev[0], s, used
	}

	t.Run("what the reviews see", func(t *testing.T) {
		e, s, used := run(t, approved(), nil, answer("reject", found("cmd/ideamill/main.go", "major")), wrong)
		if len(s.files) != 2 || used.OutputTokens != 2 {
			t.Fatalf("%d runs, %+v", len(s.files), used)
		}
		first, second := s.files[0], s.files[1]
		for name, want := range map[string]string{"change.diff": changedA, "approved.diff": "+THE APPROVED CHANGE\n", "approved.txt": "minor a.go:1: THE EARLIER FINDING",
			"different.diff": "+WHAT IS DIFFERENT\n", "conflict.txt": "docs/architecture.md\n", "target.txt": "other.go\n"} {
			if first[name] != want {
				t.Errorf("%s is %q", name, first[name])
			}
		}
		if p := first["PROMPT.md"]; !strings.Contains(p, "Judge what is different") || !strings.Contains(p, "newest target\nbranch means for the rest") || strings.Contains(p, "docs/architecture.md") {
			t.Errorf("the instructions: %s", p)
		}
		var claims []map[string]any
		if err := json.Unmarshal([]byte(second["claims.json"]), &claims); err != nil || len(claims) != 1 || len(claims[0]) != 4 || claims[0]["file"] != "cmd/ideamill/main.go" || claims[0]["problem"] != "off by one" {
			t.Errorf("the claims: %v, %s", err, second["claims.json"])
		}
		if len(second) != 3 || second["change.diff"] != changedA {
			t.Errorf("the second review sees %v", second)
		}
		for _, word := range []string{"approved", "reviewer", "another review", "first review", "conflict", "major", "m2"} {
			for name, text := range second {
				if strings.Contains(strings.ToLower(text), word) {
					t.Errorf("%s tells the second review of %q", name, word)
				}
			}
		}
		if e.Result != "passed" || e.Log != "minor cmd/ideamill/main.go:3: off by one"+ports.Doubted || !strings.Contains(e.Findings, `"severity":"minor"`) || !strings.Contains(e.Summary, "1 only minor because a second review did not agree") {
			t.Errorf("%+v", e)
		}
	})
	t.Run("without an approval", func(t *testing.T) {
		e, s, _ := run(t, nil, nil, answer("reject", found("cmd/ideamill/main.go", "major")))
		if e.Result != "failed" || len(s.files) != 1 || len(s.files[0]) != 2 || strings.Contains(s.files[0]["PROMPT.md"], "approved.diff") {
			t.Errorf("%+v, %v", e, s.files)
		}
	})

	old := found("cmd/ideamill/main.go", "major")
	for name, c := range map[string]struct {
		answers  []string
		settings map[string]any
		want     string
		runs     int
		log      string
	}{
		"both agree":                    {answers: []string{answer("reject", old), right}, want: "failed", runs: 2, log: "major cmd/ideamill/main.go:3: off by one (a second review agreed)"},
		"in the conflict":               {answers: []string{answer("reject", found("docs/architecture.md", "major"))}, want: "failed", runs: 1},
		"in the conflict and elsewhere": {answers: []string{answer("reject", old, found("docs/architecture.md", "major")), wrong}, want: "failed", runs: 2, log: ports.Doubted},
		"approve with a blocker":        {answers: []string{answer("approve", found("a.go", "blocker")), wrong}, want: "passed", runs: 2},
		"no file":                       {answers: []string{answer("reject", found(" ", "major"))}, want: "failed", runs: 1},
		"a small one":                   {answers: []string{answer("approve", found("a.go", "minor"))}, want: "passed", runs: 1},
		"a rejection for a small one":   {answers: []string{answer("reject", found("a.go", "minor"))}, want: "failed", runs: 1},
		"one of two": {answers: []string{answer("reject", old, found("a.go", "blocker")), `{"answers":[{"claim":2,"right":true},{"claim":1,"right":false}]}`},
			want: "failed", runs: 2, log: "blocker a.go:3: off by one (a second review agreed)\nminor cmd/ideamill/main.go:3: off by one" + ports.Doubted},
		"no answer to each claim":     {answers: []string{answer("reject", old), `{"answers":[]}`, right}, want: "failed", runs: 3},
		"an answer that says nothing": {answers: []string{answer("reject", old), `{"answers":[{"claim":1}]}`, wrong}, want: "passed", runs: 3},
		// With the setting a person decided about this finding before, and still does.
		"unverified":                  {answers: []string{answer("reject", old), wrong}, settings: map[string]any{"unverified": true}, want: "skipped", runs: 2, log: "unverified minor "},
		"unverified, and both see it": {answers: []string{answer("reject", old), right}, settings: map[string]any{"unverified": true}, want: "failed", runs: 2},
	} {
		if e, s, _ := run(t, approved(), c.settings, c.answers...); e.Result != c.want || len(s.files) != c.runs || !strings.Contains(e.Log, c.log) {
			t.Errorf("%s: %d runs, %+v", name, len(s.files), e)
		}
	}

	t.Run("no usable answer", func(t *testing.T) {
		s := &stub{answers: []string{answer("reject", old), "", ""}, model: "m2"}
		_, used, err := review{env: reviewEnv(true)}.Check(t.Context(), ports.CheckIn{WriterModel: "m1", Sandbox: s, Models: s, Approved: approved()})
		if err == nil || !strings.Contains(err.Error(), "the second review") || used.OutputTokens != 3 {
			t.Errorf("%v, %+v", err, used)
		}
	})
}

// When it is not sure that a finding is about an old place, it counts as in any other review.
func TestSettled(t *testing.T) {
	conflict := []string{"docs/architecture.md", "my file.md", "Makefile"}
	for file, want := range map[string]bool{
		"cmd/ideamill/main.go":              true,
		"b/cmd/ideamill/main.go":            true,
		"docs/architecture.md.go":           true,
		"docs/other.md":                     true,
		"":                                  false,
		" ":                                 false,
		"/dev/null":                         false,
		".":                                 false,
		"docs/architecture.md":              false,
		"./docs/architecture.md":            false,
		"a/docs/architecture.md":            false,
		"docs//architecture.md":             false,
		"docs/x/../architecture.md":         false,
		"docs/architecture.md:12":           false,
		"docs/architecture.md:12-14":        false,
		"/work/src/docs/architecture.md":    false,
		"architecture.md":                   false,
		"Docs/Architecture.md":              false,
		"main.go, docs/architecture.md":     false,
		"main.go (and `Makefile`)":          false,
		"my file.md":                        false,
		"\"docs/architecture.md\"":          false,
		"cmd/ideamill/main.go:12, go.mod:3": true,
	} {
		if settled(file, conflict) != want {
			t.Errorf("%q: wanted %v", file, want)
		}
	}
}
