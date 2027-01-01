package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/reserve"
)

// endedWith is a panel with one job that ended in this state with this reason.
func endedWith(t *testing.T, state, reason string) (home, job string) {
	t.Helper()
	p := newPanel(t)
	if _, err := p.s.log.Append("x", "job."+state, "J-3", map[string]any{"result": map[string]string{"state": state, "reason": reason}}); err != nil {
		t.Fatal(err)
	}
	c, _, _ := p.login("vera@example.com", nil, nil)
	_, home = p.get(c, "/")
	_, job = p.get(c, "/job?key=J-3")
	return home, job
}

func TestThePageSaysAnotherFactoryHasTheTicket(t *testing.T) {
	for state, reason := range map[string]string{"waiting": (&reserve.Busy{}).Error(), "failed": (&reserve.Lost{}).Error()} {
		home, job := endedWith(t, state, reason)
		for name, page := range map[string]string{"first page": home, "page of the job": job} {
			if !strings.Contains(page, "another factory has ") {
				t.Errorf("%s, %s: nothing about the other factory in %s", state, name, page)
			}
			for _, not := range []string{"Waits for a person", "Waiting for a person", "Review pending plans"} {
				if strings.Contains(page, not) {
					t.Errorf("%s, %s: %q is in %s", state, name, not, page)
				}
			}
		}
		if !strings.Contains(home, "No recent job needs a person.") || !strings.Contains(home, "<b>waiting</b>") {
			t.Errorf("%s: the first page says %s", state, home)
		}
	}
}

func TestThePageShowsTheRefusalOfTheServer(t *testing.T) {
	const reason = "the server does not accept the reservation of the ticket: remote: only maintainers may write <here>"
	home, job := endedWith(t, "failed", reason)
	for name, page := range map[string]string{"first page": home, "page of the job": job} {
		if !strings.Contains(page, "only maintainers may write &lt;here&gt;") {
			t.Errorf("%s: no reason in %s", name, page)
		}
		if strings.Contains(strings.ToLower(page), "another factory") {
			t.Errorf("%s: it names another factory: %s", name, page)
		}
	}
	if !strings.Contains(home, "1 job needs a person.") || !strings.Contains(home, "<b>failed</b>") {
		t.Errorf("the first page says %s", home)
	}
}
