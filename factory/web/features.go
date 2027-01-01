package web

import (
	"slices"
	"strconv"
	"strings"

	"github.com/itumor/proofmill/factory/config"
)

// guides is where the documents stand for a reader of the panel, which does not carry them itself.
const guides = "https://github.com/itumor/proofmill/blob/main/docs/factory/"

// The groups of the list, in their order on the page.
const (
	toRequest = "From ticket to request"
	alone     = "Goes on without a person"
	proves    = "Proves and watches"
)

var featureGroups = []string{toRequest, alone, proves}

// entry is one thing that Proofmill can do. Without All and Of, its setting says whether it is on.
type entry struct {
	Group, Name string
	Setting     string // its place in factory.schema.json, or "" when it stands in another file
	Off         string // what it does, for a reader who has it off
	Guide       string // below guides
	Automation  bool   // the page Automation has the switch
	All         func(c *config.Config) bool
	Of          func(c *config.Config, r config.Route) bool // for a setting of a project
}

// entries is the list on the page Setup. A test fails when a switch of the schema is neither here nor in
// noEntry. The building blocks stand in the order of config.Ports.
var entries = []entry{
	{Group: toRequest, Name: "Reads tickets", Setting: "features.intake.on", Off: "Takes tickets from the tracker.", Guide: "config.md#intake"},
	{Group: toRequest, Name: "Plans the change", Setting: "features.plan.on", Off: "Turns a ticket into a plan with checks.", Guide: "config.md#plan"},
	{Group: toRequest, Name: "Keeps jobs out of each other's way", Setting: "features.scheduler.on", Off: "Keeps two jobs out of the same files.", Guide: "config.md#scheduler"},
	{Group: toRequest, Name: "Isolates the writer", Setting: "features.sandbox.on", Off: "Runs each job in a container of its own.", Guide: "config.md#sandbox"},
	{Group: toRequest, Name: "Opens requests", Setting: "features.request.on", Off: "Pushes the branch and opens the request.", Guide: "config.md#request"},
	{Group: toRequest, Name: "Runs tests and the CI", Setting: "features.tests.on", Off: "Runs the checks of the plan and the tests of the pack.", Guide: "config.md#tests"},
	{Group: toRequest, Name: "Reviews with a model", Setting: "features.review_agent.on", Off: "A second model reads the change.", Guide: "config.md#review_agent"},
	{Group: toRequest, Name: "Runs deeper checks", Setting: "features.deeper_checks.on", Off: "Runs the policy, browser and security checks of the packs.", Guide: "config.md#deeper_checks"},
	{Group: toRequest, Name: "Watches after the merge", Setting: "features.after_merge.on", Off: "Looks at the target branch and the release after a merge.", Guide: "config.md#after_merge"},
	{Group: toRequest, Name: "Learns from corrections", Setting: "features.memory.on", Off: "Gives merged lessons to later jobs.", Guide: "config.md#memory"},
	{Group: toRequest, Name: "Asks who may do what", Setting: "features.gates.on", Off: "Decides who may start, approve and merge.", Guide: "config.md#gates"},
	{Group: toRequest, Name: "Keeps the log and the limits", Setting: "features.audit.on", Off: "Writes every action into a log that shows changes.", Guide: "config.md#audit"},
	{Group: toRequest, Name: "Chooses models", Setting: "features.model_choice.on", Off: "Says how each role reaches its model.", Guide: "config.md#model_choice"},

	{Group: alone, Name: "Tries again after a failure", Setting: "routes[].recover", Off: "Repairs a failed step or CI and goes on.", Guide: "run/README.md#recovery", Automation: true,
		Of: func(c *config.Config, r config.Route) bool { return c.Tries(r) > 0 }},
	{Group: alone, Name: "Solves merge conflicts", Setting: "routes[].resolve_conflicts", Off: "Brings an open request up to date when the target branch moves on.", Guide: "run/README.md#merge-conflicts", Automation: true,
		Of: func(_ *config.Config, r config.Route) bool { return r.Conflicts() }},
	{Group: alone, Name: "Keeps a late conflict for the person who merges", Setting: "routes[].wait_with_conflicts", Off: "A finished request that waits for you uses no tries on merge conflicts.", Guide: "run/README.md#conflicts-while-a-request-waits-for-you",
		Of: func(_ *config.Config, r config.Route) bool { return r.WaitsWithConflicts() }},
	{Group: alone, Name: "Gives a new project its first test", Setting: "routes[].baseline_test", Off: "Opens one request with a test when a new repo has none, before the other tickets.", Guide: "govern/README.md#the-first-test-of-a-new-project",
		Of: func(c *config.Config, r config.Route) bool { return c.Feature("tests").On && r.Baseline() }},
	{Group: alone, Name: "Repairs the target branch", Setting: "routes[].repair_main", Off: "Repairs the branch when a merge of the factory broke it. It needs the watch after the merge.", Guide: "learn/README.md#repair-the-main-branch", Automation: true,
		Of: func(c *config.Config, r config.Route) bool { return c.Feature("after_merge").On && r.RepairsMain() }},
	{Group: alone, Name: "Waits for an overlapping request", Setting: "routes[].hold_overlap", Off: "A job waits while an open request changes the same files.", Guide: "run/README.md#wait-instead-of-a-conflict",
		Of: func(_ *config.Config, r config.Route) bool { return r.Holds() }},
	{Group: alone, Name: "Starts the tickets in their order", Setting: "routes[].orchestrate", Off: "Tickets that change the same code file run one after the other.", Guide: "run/README.md#start-the-tickets-in-this-order",
		Of: func(_ *config.Config, r config.Route) bool { return r.Orchestrate }},
	{Group: alone, Name: "Replaces checks that prove nothing", Setting: "routes[].replace_empty_checks", Off: "Asks the planner once for a better check before the writer starts.", Guide: "judge/README.md#checks-in-a-plan",
		Of: func(c *config.Config, r config.Route) bool { return c.Feature("tests").On && r.ReplaceEmptyChecks }},
	{Group: alone, Name: "Shares a project with another factory", Setting: "routes[].reserve_tickets", Off: "Reserves each ticket at the forge, so that two factories do not work on the same one.", Guide: "run/README.md#two-factories-on-one-project",
		Of: func(_ *config.Config, r config.Route) bool { return r.ReserveTickets }},
	{Group: alone, Name: "Works on several projects at the same time", Setting: "features.scheduler.side_by_side", Off: "The projects take turns. With it they share the places.", Guide: "run/README.md#several-projects-side-by-side",
		All: (*config.Config).SideBySide},
	{Group: alone, Name: "Stops a writer that repeats itself", Setting: "routes[].repeat_stop", Off: "Ends a job that makes a refused change again.", Guide: "run/README.md#stop-a-repeated-patch",
		Of: func(_ *config.Config, r config.Route) bool { return r.StopsRepeats() }},
	{Group: alone, Name: "Takes the failed requests of bots", Setting: "routes[].bots", Off: "Repairs updates of bots such as Renovate when their CI fails.", Guide: "connect/README.md#updates-from-renovate-and-dependabot",
		Of: func(_ *config.Config, r config.Route) bool { return len(r.Bots) > 0 }},
	{Group: alone, Name: "Closes the ticket after the merge", Setting: "routes[].close_ticket", Off: "Closes the ticket when all its requests are merged.", Guide: "learn/README.md#see-the-merge-and-close-the-ticket", Automation: true,
		Of: func(_ *config.Config, r config.Route) bool { return r.Closes() }},
	{Group: alone, Name: "Merges alone", Setting: "routes[].autonomy", Off: "Merges at once, or after it has earned trust. Until then a person merges.", Guide: "govern/README.md#autonomy", Automation: true, Of: mergesAlone},
	{Group: alone, Name: "Auto mode", Setting: "routes[].auto_mode", Off: "Does everything that it can do without a person.", Guide: "guides/auto-mode.md", Automation: true,
		Of: func(_ *config.Config, r config.Route) bool { return r.Alone() && !r.Dark }},
	{Group: alone, Name: "Dark mode", Setting: "routes[].mode", Off: "Runs without people as long as the results are good.", Guide: "guides/dark.md", Automation: true,
		Of: func(_ *config.Config, r config.Route) bool { return r.Dark }},

	{Group: proves, Name: "Checks the terms of a ticket", Setting: "features.clarify.on", Off: "Stops a ticket that names something no repo has.", Guide: "judge/README.md#open-terms",
		All: func(c *config.Config) bool { return c.Feature("plan").On && c.Feature("clarify").On }}, // the planner asks
	{Group: proves, Name: "Needs a check for each line of the ticket", Setting: "features.plan.coverage.on", Off: "Refuses a plan that leaves a line of the checklist without a check.", Guide: "judge/README.md#a-check-for-each-checklist-line"},
	{Group: proves, Name: "Shows the planner what imports what", Setting: "features.plan.graph", Off: "Gives the planner the imports between the Go packages.", Guide: "judge/README.md#the-import-graph-for-the-planner"},
	{Group: proves, Name: "Lets a ticket wait for another one", Setting: "features.after_labels.on", Off: "A ticket with the label after:KEY waits for that ticket.", Guide: "config.md#after_labels"},
	{Group: proves, Name: "Writes tests from the ticket", Setting: "features.model_choice.tester", Off: "Another model writes tests before the writer starts.", Guide: "judge/README.md#what-the-tester-sees", All: (*config.Config).Tester},
	{Group: proves, Name: "Runs the scenarios of the repo", Setting: "features.tests.scenarios", Off: "Tries the change the way a user would.", Guide: "judge/README.md#scenarios"},
	{Group: proves, Name: "Finds flaky tests", Setting: "features.tests.flaky", Off: "Runs a failed test again to see whether it always fails.", Guide: "judge/README.md#a-test-that-passes-and-fails"},
	{Group: proves, Name: "Plants mistakes to try the checks", Setting: "features.tests.mutants", Off: "Shows whether the checks would notice a mistake.", Guide: "judge/README.md#would-the-checks-notice-a-mistake"},
	{Group: proves, Name: "Tests several repos together", Setting: "features.tests.together", Off: "Checks a change of several repos as one.", Guide: "config.md#tests"},
	{Group: proves, Name: "Marks findings outside the change", Setting: "features.review_agent.unverified", Off: "Leaves a finding on an unchanged file to a person.", Guide: "judge/README.md#findings-outside-the-diff"},
	{Group: proves, Name: "Shows how far a change reaches", Setting: "features.request.impact", Off: "Names in the request the Go packages that use the changed ones.", Guide: "config.md#request"},
	{Group: proves, Name: "Goes on with another model", Setting: "features.model_choice.failover", Off: "Takes the next model when one is not available.", Guide: "config.md#model_choice",
		All: func(c *config.Config) bool { return c.Feature("model_choice").On && c.Failover() }},
	{Group: proves, Name: "Pauses after many failures", Setting: "features.breaker.on", Off: "Starts no new job when too many failed.", Guide: "guides/auto-mode.md#breaker-for-the-whole-factory"},
	{Group: proves, Name: "Writes a ticket for a cause that comes back", Setting: "features.detect.on", Off: "Finds what stopped several jobs and writes a ticket.", Guide: "learn/README.md#write-a-ticket-for-a-cause-that-comes-back"},
	{Group: proves, Name: "Shows the alerts that fire", Setting: "features.incidents.on", Off: "Asks your source of alerts with proofmill incidents.", Guide: "learn/README.md#see-which-alerts-fire-now"},
	{Group: proves, Name: "Drafts lessons by itself", Setting: "features.memory.learn", Off: "Drafts and tests a lesson after a hard job.", Guide: "learn/README.md#lessons-that-the-factory-drafts-by-itself"},
	// Its switch is in update.json, in a folder of the updater that the panel does not know.
	{Group: proves, Name: "Updates itself", Off: "Takes a newer version and goes back when it is worse.", Guide: "guides/self-update.md"},
}

// noEntry holds the switches of the schema that are not on the page, each with the reason.
var noEntry = map[string]string{
	"allow_auto_mode":                           "it is a permission for the projects and does nothing by itself",
	"limits.scale_parallel":                     "it changes how a limit is counted, and the limits have a list of their own",
	"features.detect.own_problems.<name>.label": "it is a detail of the tickets that detect writes",
	"features.rollout.on":                       "this version only checks the steps and starts nothing with it",
}

// mergesAlone says whether some kind of change may merge without a person, at once or on earned trust.
func mergesAlone(c *config.Config, r config.Route) bool {
	kinds := []string{"default"}
	if m, ok := r.Autonomy.(map[string]any); ok {
		for k := range m {
			kinds = append(kinds, k)
		}
	}
	return guarded(c) && slices.ContainsFunc(kinds, func(k string) bool {
		level := r.Level(k, c.Protected())
		return level == "auto" || level == "auto_now"
	})
}

// port is the building block that e belongs to, and the path of its switch inside it.
func (e entry) port() (string, []string) {
	path := strings.Split(e.Setting, ".")
	if len(path) < 3 || path[0] != "features" {
		return "", nil
	}
	return path[1], path[2:]
}

// switched says whether the switch at path is on. A part of a building block that is off is off.
func switched(f config.Feature, path []string) bool {
	if !f.On || len(path) == 1 && path[0] == "on" {
		return f.On // it can be on without a setting
	}
	var v any = f.Settings
	for _, key := range path {
		m, _ := v.(map[string]any)
		v = m[key]
	}
	return v == true
}

// state says whether e is on for the whole factory, or else in which projects.
func (e entry) state(c *config.Config) (all bool, projects []string) {
	of := e.Of
	if port, path := e.port(); e.All != nil {
		return e.All(c), nil
	} else if of == nil && port != "" {
		if switched(c.Feature(port), path) {
			return true, nil
		}
		of = func(c *config.Config, r config.Route) bool { return switched(c.FeatureOf(port, r), path) }
	}
	if of != nil {
		for _, r := range c.Routes {
			if of(c, r) {
				projects = append(projects, routeName(r))
			}
		}
	}
	return false, projects
}

// featureRow is an entry as the page shows it. Only fixed texts, the names of providers and those of
// projects are in it, never a block of the config, because a block may hold a secret.
type featureRow struct {
	Name, State string
	By          string // who does it or for whom, when it is on
	Off, Link   string // when it is not
	Where       string // the text of the link
}

type featureGroup struct {
	Name, Third string // Third is the heading of the last column
	Rows        []featureRow
}

// featureList returns the groups of the page, and how many entries they have together.
func featureList(c *config.Config) (groups []featureGroup, n int) {
	project := -1 // whose switches a link shows: those of the base cannot change
	if len(c.Routes) > 0 {
		project = 0
		for i := range c.Routes {
			if !c.FromBase(i) {
				project = i
				break
			}
		}
	}
	for _, name := range featureGroups {
		g := featureGroup{Name: name, Third: "Details"}
		if name == toRequest {
			g.Third = "Done by"
		}
		for _, e := range entries {
			if e.Group != name {
				continue
			}
			row := featureRow{Name: e.Name, State: "on"}
			switch all, projects := e.state(c); {
			case all && name == toRequest:
				port, _ := e.port()
				row.By = strings.Join(c.Feature(port).Names(), ", ")
			case all:
				row.By = "the whole factory"
			case len(projects) > 0:
				row.By = strings.Join(projects, ", ")
			default:
				row.State, row.Off, row.Link, row.Where = "off", e.Off, guides+e.Guide, "Guide"
				if e.Setting == "" {
					row.State = "set up outside the panel"
				}
				if e.Automation && project >= 0 {
					row.Link, row.Where = "/setup/automation?n="+strconv.Itoa(project), "Automation"
				}
			}
			g.Rows = append(g.Rows, row)
		}
		groups, n = append(groups, g), n+len(g.Rows)
	}
	return groups, n
}
