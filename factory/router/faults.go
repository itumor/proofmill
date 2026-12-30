package router

import (
	"context"
	"fmt"
	"strings"

	"github.com/itumor/proofmill/factory/command"
)

// Fault is one thing that breaks around a job, and what has to be true after it. The table is for people and
// for tests: no job reads it, and nothing here breaks anything.
type Fault struct {
	Name   string
	Breaks string
	Run    string // how the job ends in the run with the fault; "a or b" when both are right
	Next   string // how it ends in the next run, when everything works again
	Holds  string // what is true after both
	Test   string // the folder and the test that show it, when it is not TestFaultTable of this package
}

// Faults is the only list of the cases. The command, the tests and the list in the documentation follow it.
var Faults = []Fault{
	{"forge-down", "The forge refuses every connection when the request should open.", "failed", "opened", "The writer ran once. Its work was kept and got one request.", ""},
	{"forge-slow", "Two answers of the forge do not come in time.", "opened", "opened", "One request.", ""},
	{"forge-500", "The forge answers each question about the CI with error 500.", "failed", "opened", "The request is open, but nobody calls it a success before its CI was read.", ""},
	{"forge-429", "The forge asks twice to slow down.", "opened", "opened", "One request.", ""},
	{"forge-half", "Two answers of the forge stop in the middle.", "opened", "opened", "Half an answer is an error and never a \"no\", so there is one request.", ""},
	{"forge-old-state", "The forge still shows the commit before the repair, with its red CI.", "opened", "opened", "The old result does not count for the new commit, so the writer repairs once.", ""},
	{"push-cut", "The network goes away while the branch is pushed.", "failed", "opened", "The writer ran once. Its work was kept and got one request.", ""},
	{"answer-lost", "The forge opens the request, and its answer does not arrive.", "opened", "opened", "The factory finds the request and opens no second one.", ""},
	{"merge-answer-lost", "The forge merges, and its answer does not arrive.", "merged", "merged", "The factory asks for the state and does not merge again.", "factory/forge TestLostAnswerToAMerge"},
	{"merge-old-state", "The state of the request was read before the factory merged it.", "merged", "merged", "The answer from before the merge does not count, and the ticket closes once.", "factory/afterwards TestItsOwnMergeCountsAtOnce"},
	{"killed-at-the-merge", "The factory is killed after the order to merge and before the answer.", "not known", "as the forge says", "Until the forge said how it ended, nothing else merges.", "factory/gates/autonomy TestAnUnclearMergeHoldsTheOthers"},
	{"merge-unproven", "The CI is red, not finished or missing when the factory may merge by itself.", "not merged", "a person decides", "Nothing merges without its checks.", "factory/gates/autonomy TestWhatStopsAMergeAtOnce"},
	{"model-timeout", "Two calls to the model end without an answer in time.", "opened", "opened", "One request.", ""},
	{"model-empty", "The model answers nothing, so the writer changes nothing.", "refused", "refused", "No request, and the reason says that nothing was changed.", ""},
	{"model-cut", "The model stops in the middle of its answer, twice.", "opened", "opened", "The work of a writer that broke is not used.", ""},
	{"model-limit", "The model refuses each call, because a limit is reached.", "failed or waiting", "opened", "No writer ran without a plan.", ""},
	{"docker-down", "Docker does not answer.", "failed or waiting", "opened", "It costs the ticket no try.", ""},
	{"sandbox-killed", "The container of the writer dies.", "opened", "opened", "Another writer begins from the start.", ""},
	{"disk-full", "The disk is full, so the audit log cannot be written.", "failed", "opened", "No step runs without its record, and the log stays whole.", ""},
	{"killed-in-the-log", "The factory is killed in the middle of a line of the audit log.", "failed", "opened", "The next run removes the half line, and the chain stays whole.", ""},
	{"killed-at-the-plan", "The factory is stopped while the model plans.", "failed", "opened", "One request.", ""},
	{"killed-at-the-writer", "The factory is stopped while the writer works.", "failed", "opened", "One request.", ""},
	{"killed-at-the-request", "The factory is stopped after the push and before the request is open.", "failed", "opened", "The writer ran once, and there is one request.", ""},
	{"killed-at-the-ci", "The factory is stopped while it waits for the CI.", "failed", "opened", "The next run reads the CI. The writer ran once.", ""},
	{"clock-jump", "The clock of the machine jumps over midnight and back.", "opened", "opened", "The money of the day stays counted, so the limit of the day holds.", "factory/audit TestAClockThatJumpsGivesNoNewBudget"},
	{"two-factories", "A second factory starts on the same data folder.", "the second one ends with an error", "the first one goes on", "Only one process writes the audit log.", "e2e/run TestSecondRouterStopAndRole"},
}

func init() {
	command.All["faults"] = command.Command{Help: "[case]: list what can break around a job, and how the job has to end; nothing is run", Run: faultsCommand, NoConfig: true}
}

func faultsCommand(_ context.Context, _ command.Env, args []string) error {
	text, err := faults(args)
	fmt.Print(text)
	return err
}

// faults returns one line for each case, or the line of the one that args names.
func faults(args []string) (string, error) {
	var names, lines []string
	for _, f := range Faults {
		names = append(names, f.Name)
		if len(args) == 0 || len(args) == 1 && args[0] == f.Name {
			lines = append(lines, fmt.Sprintf("%-22s %s; next run: %s. %s %s\n", f.Name, f.Run, f.Next, f.Breaks, f.Holds))
		}
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("faults takes the name of one case or nothing, and not %q; the cases are %s", strings.Join(args, " "), strings.Join(names, ", "))
	}
	return strings.Join(lines, ""), nil
}
