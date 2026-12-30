package afterwards

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
)

// runRunbook runs the command as the command line does and returns what it printed.
func runRunbook(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	runErr := command.All["runbook"].Run(t.Context(), command.Env{}, args)
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

// refused runs the command and wants no output, and an error with all of these words.
func refused(t *testing.T, args []string, want ...string) {
	t.Helper()
	out, err := runRunbook(t, args...)
	if err == nil {
		t.Fatalf("%v was accepted: %s", args, out)
	}
	if out != "" {
		t.Errorf("%v printed %q", args, out)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%v: %q is not in: %v", args, w, err)
		}
	}
}

func runbookFile(t *testing.T, text string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "runbook.yaml")
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestRunbookPrintsApprovedSteps(t *testing.T) {
	const http = "http: shop does not answer, approved by Dana Reyes\n" +
		"  1. restart_service: restart the service, with the same release\n" +
		"  2. previous_release: put the release before this one back\n" +
		"  3. notify_person: tell the person on call\n"
	const pipeline = "pipeline: pipeline is red, approved by Sam Okoro\n" +
		"  1. rerun_pipeline: run the failed pipeline once more\n" +
		"  2. draft_revert: draft a request that reverts the merge\n"
	file := "testdata/runbook/approved.yaml"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{file, "http"}, http},
		{[]string{file}, http + pipeline},
	} {
		if out, err := runRunbook(t, c.args...); err != nil || out != c.want {
			t.Errorf("%v: %v\n%s", c.args, err, out)
		}
	}
}

func TestRunbookRefusesMissingApprover(t *testing.T) {
	// The bad entry is for http. The file is refused for every other kind too.
	for _, args := range [][]string{{"http"}, {"pipeline"}, nil} {
		refused(t, append([]string{"testdata/runbook/no-approver.yaml"}, args...), "shop does not answer", "approver is missing")
	}
	for _, approver := range []string{"", `""`, `"  "`, "~", "null", `"\u200b"`, "[Dana]"} {
		refused(t, []string{runbookFile(t, "- {name: blank one, kind: http, steps: [restart_service], approver: "+approver+"}\n")}, "blank one", "approver")
	}
}

func TestRunbookRefusesShellStep(t *testing.T) {
	refused(t, []string{"testdata/runbook/shell-step.yaml", "http"}, "shop does not answer", "step 2", "shell command")
	for _, step := range []string{"shell", "{kind: shell, command: ls}", "{command: ls}", `"bash -c ls"`, "run"} {
		refused(t, []string{runbookFile(t, "- {name: sly one, kind: http, approver: Dana, steps: ["+step+"]}\n")}, "sly one", "shell command")
	}
}

func TestRunbookRefusesForbiddenSteps(t *testing.T) {
	for step, want := range map[string]string{
		"delete_data":                     "delete data",
		"force_push":                      "force push",
		"destroy":                         "destroy",
		"drop":                            "drop",
		`"DROP old volumes"`:              "drop",
		"{kind: destroy}":                 "destroy",
		"make_coffee":                     "make_coffee",
		"Restart_Service":                 "not allowed",
		"{restart_service: now}":          "not allowed",
		"[restart_service]":               "plain word",
		`""`:                              "not allowed",
		"restart_service, delete_volumes": "step 2",
	} {
		refused(t, []string{runbookFile(t, "- {name: bad one, kind: http, approver: Dana, steps: ["+step+"]}\n")}, "bad one", want)
	}

	const good = "name: bad one, kind: http, approver: Dana, steps: [restart_service]"
	for text, want := range map[string]string{
		"- {" + good + ", policy: open}":                              `"policy"`,
		"- {policy: open, " + good + "}":                              "bad one",
		"- {" + good + ", approver: Eve}":                             "twice",
		"- {" + good + "}\n- {" + good + "}":                          "same name",
		"- {name: bad one, kind: smoke, approver: D, steps: [drop]}":  "smoke",
		"- {name: bad one, kind: http, approver: Dana, steps: []}":    "at least one step",
		"- {name: bad one, kind: http, approver: Dana}":               "at least one step",
		"- {kind: http, approver: Dana, steps: [restart_service]}":    "entry 1: name is missing",
		"- {" + good + "}\n---\n- {name: more}":                       "more than one document",
		"- restart_service":                                           "entry 1",
		"sandbox: {on: false}":                                        "not a list",
		"":                                                            "no entry",
		"- {name: \"a\\nb\", kind: http, approver: D, steps: [drop]}": "cannot be printed",
	} {
		refused(t, []string{runbookFile(t, text+"\n")}, want)
	}
}

func TestRunbookRefusesWrongWords(t *testing.T) {
	file := "testdata/runbook/approved.yaml"
	refused(t, nil, "needs a file")
	refused(t, []string{file, "http", "extra"}, `"extra"`)
	refused(t, []string{file, "smoke"}, `"smoke"`, "terraform_state")
	refused(t, []string{file, "argocd"}, "no entry", "argocd")
	refused(t, []string{"testdata/runbook/nowhere.yaml"}, "nowhere.yaml")
}
