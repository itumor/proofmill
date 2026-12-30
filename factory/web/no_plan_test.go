package web

import (
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func TestNoPlanReasonOnThePage(t *testing.T) {
	p := newPanel(t)
	c, _, _ := p.login("vera@example.com", nil, nil)
	for job, x := range map[string]struct{ reason, want string }{
		"J-1": {"the <b>code</b> was not found in the repo", "the &lt;b&gt;code&lt;/b&gt; was not found in the repo"},
		"J-2": {"[text withheld: it contains a AWS key]", "[text withheld: it contains a AWS key]"},
	} {
		p.s.log.Append("x", "gate.start", job, ports.Decision{Allow: true})
		p.s.log.Append("x", "job.refused", job, map[string]any{"result": map[string]string{"ticket": job, "state": "refused", "reason": "refused: no plan is possible: " + x.reason}})
		_, page := p.get(c, "/job?key="+job)
		page, _, _ = strings.Cut(page, "<h2>Records</h2>") // the reason has to stand in the page itself
		if !strings.Contains(page, "refused: no plan is possible: "+x.want) {
			t.Errorf("%s does not show the reason:\n%s", job, page)
		}
	}
}
