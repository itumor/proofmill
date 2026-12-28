package run

import (
	"fmt"
	"strings"
	"testing"
)

// The ticket has no plan. A model writes the plan, a second one the change and a third one the review,
// each in a sandbox of its own. The stub model knows its role from the files that it gets.
func TestPlannerWriterAndReviewerInOneJob(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	proxyImage := image(t)
	net, _ := network(t)
	harnessImage(t, "opencode")
	for verdict, want := range map[string]int{"approve": 1, "reject": 0} {
		t.Run(verdict, func(t *testing.T) {
			t.Parallel()
			repo := f.repo(t, 1)
			plan := fmt.Sprintf(`{"scope":"Multiply instead of add","changes":[{"repo":"factory/%s","files":["times1.sh"]}],"risk_class":"code",`+
				`"acceptance_checks":[{"name":"unit test","command":"sh test1.sh"}],"expected_result":"the test passes"}`, repo)
			findings := "[]"
			if verdict == "reject" {
				findings = `[{"file":"times1.sh","line":1,"severity":"high","problem":"planted objection"}]`
			}
			review := fmt.Sprintf(`{"verdict":%q,"findings":%s}`, verdict, findings)
			server := stub(t, net, "STUB_COMMAND=if [ -f change.diff ]; then echo '"+review+"' > review.json; elif [ -d repos ]; then echo '"+plan+"' > plan.json; else "+
				strings.ReplaceAll(fix, "times.sh", "times1.sh")+"; fi")
			model := func(name string) string {
				return fmt.Sprintf(`{ harness: opencode, provider: openai-compatible, model: %s, url: "http://%s:8000/v1", key: %s }`, name, server, "env:PROOFMILL_FAKE_MODEL_KEY")
			}
			x := configured(t, f, f.url, repo, fmt.Sprintf("network: %s, proxy_image: %q", net, proxyImage),
				"  model_choice: { on: true, prices: { plan-model: { input: 1, output: 1 }, write-model: { input: 1, output: 1 }, review-model: { input: 1, output: 1 } } }\n  review_agent: { on: true }\n",
				"models:\n  planner: "+model("plan-model")+"\n  writer: "+model("write-model")+"\n  reviewer: "+model("review-model")+"\nlimits: { repair_rounds: 0 }\n")
			whole := ticket(1, "wrong result")
			x.ticket(t, 1, whole[:strings.Index(whole, "plan:\n")])
			out, err := x.run(t)
			branches, pulls := f.seen(t, repo)
			if len(branches) != want || len(pulls) != want || (err == nil) != (want == 1) {
				t.Fatalf("%v and %d requests: %v\n%s\nmodel server: %s", branches, len(pulls), err, out, docker(t, "logs", server))
			}
			if want == 1 {
				if got := f.file(t, repo, "proofmill/T-1", program(1)); !strings.Contains(got, "$1 * $2") {
					t.Errorf("branch holds %q", got)
				}
			} else if !strings.Contains(out, "review") {
				t.Error("the refusal does not name the review:", out)
			}
		})
	}
}
