package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWhoDecides(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	with := func(block string) string {
		return strings.Replace(automated, "    autonomy: auto\n", "    autonomy: auto_now\n    who_decides: "+block+"\n", 1)
	}
	load := func(block string) (*Config, error) { return Load(placed(t, with(block))) }

	c, err := Load(placed(t, automated))
	if err != nil {
		t.Fatal(err)
	}
	for _, class := range append(c.Guarded(), "code", "") {
		if r := c.Routes[0]; r.Decides(class) != Person || r.Asks(class) {
			t.Errorf("nobody chose anything, and a person does not decide about %q", class)
		}
	}
	if c, err = load("{ data_deletion: second_review, unclassified: person }"); err != nil {
		t.Fatal(err)
	}
	r := c.Routes[0]
	if !r.Asks("data_deletion") || r.Decides("unclassified") != Person || r.Decides("secrets") != Person || c.Routes[1].Asks("data_deletion") {
		t.Errorf("%+v", r.WhoDecides)
	}
	if l := r.Level("data_deletion", c.Protected()); l != "propose" {
		t.Error("the choice lifted the protection:", l)
	}
	if r.Autonomy = "auto"; r.Asks("data_deletion") {
		t.Error("a project that does not merge at once asks a second review")
	}
	// Two things guard the classes that nobody may choose: reading the file, and the question itself.
	for _, class := range []string{"factory_policy", "secrets"} {
		if _, err := load("{ " + class + ": second_review }"); err == nil || !strings.Contains(err.Error(), "only a person decides about "+class) {
			t.Errorf("%s: %v", class, err)
		}
		if _, err := load("{ " + class + ": person }"); err != nil {
			t.Errorf("%s: person is what counts anyway: %v", class, err)
		}
		if (Route{AutoMode: true, WhoDecides: map[string]string{class: SecondReview}}).Asks(class) {
			t.Error("a second review decides about", class)
		}
	}
	if _, err := load("{ data_deletion: nobody }"); err == nil {
		t.Error("an unknown value is accepted")
	}
	if c, err = load("{ data_deletoin: second_review }"); err == nil && !strings.Contains(strings.Join(c.Problems(), " "), "data_deletoin") {
		t.Error("a class that does not exist has no message:", c.Problems())
	}

	for _, kept := range []string{"in the file", "in the changes file"} {
		file, changes := placed(t, automated), []string(nil)
		if kept != "in the file" {
			changes = []string{filepath.Join(t.TempDir(), "changes.yaml")}
			if err := os.WriteFile(changes[0], []byte("limits: { parallel: 2 }\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		c, err := Load(file, changes...)
		if err != nil {
			t.Fatal(err)
		}
		before := c.Routes[0].Automation()
		a := before
		a.Merge, a.Who = "auto_now", map[string]string{"data_deletion": SecondReview, Unclassified: SecondReview}
		if c, err = flip(t, file, 0, a, changes...); err != nil {
			t.Fatal(kept, err)
		}
		if got := c.Routes[0].SecondClasses(); !slices.Equal(got, []string{"data_deletion", Unclassified}) || len(c.Routes[1].SecondClasses()) > 0 {
			t.Errorf("%s: %q", kept, got)
		}
		for _, class := range []string{"factory_policy", "secrets"} {
			a.Who = map[string]string{class: SecondReview}
			if _, err := flip(t, file, 0, a, changes...); err == nil || !strings.Contains(err.Error(), "only a person decides about "+class) {
				t.Errorf("%s: %s was saved: %v", kept, class, err)
			}
		}
		if c, err = flip(t, file, 0, before, changes...); err != nil || len(c.Routes[0].SecondClasses()) > 0 || !c.Routes[0].SameSwitches(Route{}.Switched(c.Routes[0])) {
			t.Errorf("%s: it does not go back: %v", kept, err)
		}
	}

	// Another choice is another way to work, also in auto mode, so that a sweep sees it.
	one, two := Route{AutoMode: true}, Route{AutoMode: true, WhoDecides: map[string]string{"data_deletion": SecondReview}}
	if one.SameSwitches(two) || !two.MergesMore(one) || one.MergesMore(two) {
		t.Error("the choice makes no difference")
	}
	if two.WhoDecides = map[string]string{"data_deletion": Person}; !one.SameSwitches(two) || two.MergesMore(one) {
		t.Error("the default makes a difference")
	}

	c, err = load("{ data_deletion: second_review }")
	if err != nil {
		t.Fatal(err)
	}
	c.Models = map[string]Model{"writer": {Provider: "p", Model: "a"}, "reviewer": {Provider: "p", Model: "b"}}
	if c.SecondReviewer() != "reviewer" || strings.Contains(strings.Join(c.Problems(), " "), "second review uses") {
		t.Error("control:", c.SecondReviewer(), c.Problems())
	}
	c.Models["second_reviewer"] = Model{Provider: "p", Model: "a"}
	if c.SecondReviewer() != "second_reviewer" || !strings.Contains(strings.Join(c.Problems(), " "), "no model may decide about its own work") {
		t.Error("the model of the writer decides:", c.SecondReviewer(), c.Problems())
	}
}

func TestWhoDecidesInAnExtendingFile(t *testing.T) {
	can(t, "resolve_conflicts", "auto_now")
	for _, x := range []struct {
		who, allow string
		ok         bool
	}{
		{"second_review", "", false},
		{"second_review", "allow_auto_mode: false\n", false},
		{"second_review", "allow_auto_mode: true\n", true},
		{"person", "", true},
	} {
		base := companyFile + x.allow
		file, company, _ := extending(t, strings.Replace(ownRoutes, "autonomy: auto }", "autonomy: auto, who_decides: { data_deletion: "+x.who+" } }", 1))
		if err := os.WriteFile(company, []byte(base), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(file)
		if (err == nil) != x.ok || !x.ok && !strings.Contains(err.Error(), "the base does not set allow_auto_mode") {
			t.Errorf("%s with %q: %v", x.who, x.allow, err)
		}
	}
}
