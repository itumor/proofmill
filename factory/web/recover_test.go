package web

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
)

func TestProjectRecover(t *testing.T) {
	t.Setenv("PROOFMILL_TEST_TOKEN", "x")
	p, file := withFile(t)
	admin, _, _ := p.login("admin@example.com", nil, nil)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// fields fills in the form of project n, or of a new one when n is empty.
	fields := func(n, name, tries string) url.Values {
		t.Helper()
		code, form := p.get(admin, "/setup/project?n="+n)
		if code != 200 || !strings.Contains(form, "0 turns it off") {
			t.Fatal(code, form)
		}
		v := with(carry(form), "name", name, "from", "gh", "labels", "factory", "to", "gh", "repos", "shop/"+strings.ToLower(name), "level", "propose", "recover", tries, "step", "check")
		v["pack"] = []string{"go"}
		return v
	}
	// save goes through the review, which must show the row, and returns what the file says then.
	save := func(n, name, tries, row string) *int {
		t.Helper()
		before := read()
		code, review := p.post(admin, "/setup/project", fields(n, name, tries))
		if code != 200 || !strings.Contains(review, `<th scope="row">Try again after a failure</th>`+row) {
			t.Fatalf("the review of %q: %d %s", tries, code, review)
		}
		if read() != before {
			t.Fatal("the review changed the file")
		}
		if code, back := p.post(admin, "/setup/project", with(carry(review), "step", "back")); code != 200 || !strings.Contains(back, `name="recover" value="`+tries+`"`) {
			t.Errorf("the way back loses %q: %d", tries, code)
		}
		if code, page := p.post(admin, "/setup/project", with(carry(review), "step", "save")); code != 200 {
			t.Fatal(code, page)
		}
		c, err := config.Load(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range c.Routes {
			if r.Name == name {
				return r.Recover
			}
		}
		t.Fatal("no project", name)
		return nil
	}
	const none = "<td><i>empty</i></td>"

	if got := save("", "Docs", "2", none+"<td>2</td>"); got == nil || *got != 2 {
		t.Error("add:", got)
	}
	if got := save("0", "Web", "5", none+"<td>5</td>"); got == nil || *got != 5 {
		t.Error("change:", got)
	}
	if got := save("0", "Web", "0", "<td>5</td><td>0</td>"); got == nil || *got != 0 {
		t.Error("0 is not off:", got)
	}
	if _, form := p.get(admin, "/setup/project?n=0"); !strings.Contains(form, `name="recover" value="0"`) {
		t.Error("the form does not show the 0 of the file")
	}

	before := read()
	for _, n := range []string{"", "0"} {
		for _, bad := range []string{"6", "-1", "1.5", "often"} {
			for _, step := range []string{"check", "save"} {
				code, page := p.post(admin, "/setup/project", with(fields(n, "Web", bad), "step", step))
				if code != 422 || !strings.Contains(page, `role="alert">How often a project tries to recover must be a whole number from 0 to 5.</p>`) || !strings.Contains(page, `name="recover" value="`+bad+`"`) {
					t.Errorf("project %q, %s with %q: %d", n, step, bad, code)
				}
			}
		}
	}
	if read() != before {
		t.Error("a refused number changed the file")
	}

	if got := save("0", "Web", "", "<td>0</td>"+none); got != nil {
		t.Error("clear:", *got)
	}
	if n := strings.Count(read(), "recover:"); n != 1 { // the one of Docs
		t.Errorf("%d keys are left:\n%s", n, read())
	}
	if code, review := p.post(admin, "/setup/project", fields("", "Blog", "")); code != 200 || strings.Contains(review, "Try again after a failure") {
		t.Error("an empty field of a new project is a change:", code)
	}
	// What stands in the field does not matter to somebody who removes the project.
	if code, page := p.post(admin, "/setup/project", with(fields("0", "Web", "often"), "step", "remove")); code != 200 || !strings.Contains(page, "Remove Web") {
		t.Error("remove:", code)
	}
}
