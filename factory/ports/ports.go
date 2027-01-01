// Package ports holds one Go interface for each feature that the router calls, and the list of
// providers. The JSON form for external providers is in contracts/.
package ports

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/internal/domain"
)

// Env is everything a provider gets when it is made.
type Env struct {
	Config *config.Config
	Route  config.Route
	// Name is the configured provider, for example "docker" or "exec:./my-check".
	Name string
	// Settings is the feature's block in factory.yaml.
	Settings map[string]any
	// Data is a private folder for state that must survive a restart.
	Data string
	// Record writes to the audit log. Work stops when it fails.
	Record func(action, job string, detail any) error
}

// Intake connects a tracker (feature 1).
type Intake interface {
	// Workflow returns the tracker's part of the orchestrator config. dir is a folder for its files.
	Workflow(dir string) (map[string]any, error)
	// Ticket turns an issue into a ticket. The plan is nil unless a person wrote one in the ticket.
	Ticket(ctx context.Context, issue domain.Issue) (contract.Ticket, *contract.Plan, error)
}

// Closer is an intake that can close the ticket of a job and open it again. An external program does
// not have it. Both calls change nothing when they did their work before, also when that call was cut
// off half way. kept says why the ticket was left alone, which is for good.
type Closer interface {
	Close(ctx context.Context, e Ended) (kept string, err error)
	Reopen(ctx context.Context, e Ended) (kept string, err error)
	// Closable finds a status "done" that the tracker does not have, before a merge needs it.
	Closable(ctx context.Context) error
}

// Parter is an intake that can leave the ticket of a job open when only a part of it is merged: it comments and
// takes the labels away with which the factory finds the ticket. Like the calls of Closer it changes nothing when
// it did its work before. An external program does not have it, and then nothing happens to the ticket.
type Parter interface {
	Part(ctx context.Context, e Ended) (kept string, err error)
}

// Commenter is an intake that can write a comment on the ticket of a job. An external program does not have it.
type Commenter interface {
	// Comment adds text to the ticket and changes nothing else. Each call writes a new comment.
	Comment(ctx context.Context, t contract.Ticket, text string) error
}

// Watcher is an intake that can say whether a ticket is closed. An external program does not have it.
type Watcher interface {
	Closed(ctx context.Context, t contract.Ticket) (bool, error)
}

// Finder is an intake that can look up any ticket of its tracker by the key that a job has, also one that
// the route does not take. Upper and lower case do not matter. ErrNotFound says that the tracker has no
// such ticket. An external program does not have it.
type Finder interface {
	FindTicket(ctx context.Context, key string) (Found, error)
}

// Found is a ticket that another one names.
type Found struct {
	Key    string // as the tracker writes it
	Labels []string
	Closed bool
}

// Opener is an intake that can write a ticket which its own route takes. An external program does not have
// it. The first line of body tells the ticket from all others: when it is there already, Open returns it.
type Opener interface {
	Open(ctx context.Context, title, body string) (url string, err error)
}

// ErrNoTicket says that the tracker of a route takes no ticket from us, and that asking again is no use.
var ErrNoTicket = errors.New("the factory cannot write a ticket here")

// ErrNoRerun says that a forge cannot start the checks of a commit again.
var ErrNoRerun = errors.New("the checks cannot be started again from here")

// ErrRunning says that a forge starts the failed checks of a commit again only when the others have ended.
var ErrRunning = errors.New("other checks of the commit still run")

type Ended struct {
	Ticket  contract.Ticket // as the job read it
	Since   time.Time       // the last merge
	Moved   time.Time       // until then the factory itself may have changed the status
	Comment string          // its first line names the job, and tells our comment from all others
	Newest  bool            // no later run of the job began, so a ticket that still has its first status was not given back
	First   bool            // the job ends before its writer, so the ticket has to have its first status ("todo") still
}

// ErrOtherTicket says that the tracker of a route has no such ticket, or one with another address.
var ErrOtherTicket = errors.New("the ticket is not the one that the job was made for")

// Planner writes the plan (feature 2).
type Planner interface {
	Plan(ctx context.Context, in PlanIn) (contract.Plan, contract.Usage, error)
}

// NoPlan is the error of a planner that found out that no change in the repos can solve the ticket. The job
// ends as refused. Reason comes from a model, so nobody may show it before it was searched for secrets.
type NoPlan struct{ Reason string }

func (e *NoPlan) Error() string { return "refused: no plan is possible: " + e.Reason }

type PlanIn struct {
	Ticket  contract.Ticket
	Given   *contract.Plan
	Repos   []string
	Lessons []Lesson
	// Base is the commit that the planner reads, for a job that is done again. It needs exactly one repo.
	// Empty: the newest of the default branch.
	Base string
	// Refused holds the earlier plans of this run and why their changes were refused. Empty for the first plan.
	Refused string
}

// Replacer is an optional part of a Planner: it writes a plan once more, with other checks in place of those that prove
// nothing. The caller compares the plans, so an answer may be wrong. An external program does not have it.
type Replacer interface {
	Replace(ctx context.Context, in PlanIn, first contract.Plan, empty []EmptyCheck) (contract.Plan, contract.Usage, error)
}

// EmptyCheck is an acceptance check that proves nothing, and why.
type EmptyCheck struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Repo    string `json:"repo,omitempty"`
	Reason  string `json:"reason"`
}

// Scheduler gives one writer at a time each area, for example "team/app:web/" (feature 3).
type Scheduler interface {
	Acquire(ctx context.Context, job string, areas []string) (release func(), err error)
}

// Sandbox runs untrusted work (feature 4).
type Sandbox interface {
	Ready(ctx context.Context, image string) error
	Run(ctx context.Context, r Run) (Outcome, error)
}

type Run struct {
	Image    string
	Repo     string // the repo of the plan that Source holds; /work/job/repo.txt
	Source   string // folder that is copied in as /work/src
	Plan     contract.Plan
	Ticket   contract.Ticket
	Feedback string // why the last round failed; the worker finds it in /work/job/feedback.txt
	Findings string // JSON array of what the review found in the last round; /work/job/findings.json. Empty: no such file
	Guide    string // what the packs say about the language; /work/job/guide.md
	Command  []string
	Limits   contract.Limits
	Role     string // model role that may be used; empty: no model
	Result   string // folder that receives the changed files; empty: nothing comes back

	// ModelRole is the role in models whose way, model and key the run uses in place of those of Role,
	// because the plan names a profile. Usage and transcripts stay with Role. Empty: Role.
	ModelRole string
}

type Outcome struct {
	ExitCode int
	Log      string // last part of the worker's output
	Usage    contract.Usage
}

// Forge is where code and requests live (feature 5).
type Forge interface {
	// Base checks that the router may push to repo and returns the default branch.
	Base(ctx context.Context, repo string) (string, error)
	// Remote returns the clone address without a credential, the variables that give git the
	// credential, and every form of the secret, so that the router can look for it in patches.
	Remote(repo string) (url string, env, secrets []string)
	// Find returns the request of a branch, or ErrNotFound.
	Find(ctx context.Context, repo, base, branch string) (Request, error)
	Open(ctx context.Context, in OpenIn) (Request, error)
	State(ctx context.Context, repo, id string) (RequestState, error)
	// Merge refuses when the head is not expectedHead any more.
	Merge(ctx context.Context, repo, id, expectedHead string) error
}

var ErrNotFound = errors.New("not found")

// ErrRefused marks an error of Forge.Merge with which the forge said no to this request. Any other error says
// nothing about the request: the forge is away or busy, or somebody stopped the factory.
var ErrRefused = errors.New("refused")

// ErrNotAsked marks an error of Forge.Merge before the call that merges: the factory itself held the merge back,
// for example because somebody stopped it. It says nothing about the forge.
var ErrNotAsked = errors.New("not asked")

type marked struct {
	error
	mark error
}

func (m marked) Unwrap() []error { return []error{m.error, m.mark} }

// NotAsked marks an error with ErrNotAsked. The text stays the same.
func NotAsked(err error) error { return marked{err, ErrNotAsked} }

// Refused marks an error with ErrRefused. The text stays the same.
func Refused(err error) error { return marked{err, ErrRefused} }

// ErrNotStarted marks the error of a sandbox whose worker never ran: Docker is stopped, an image is
// missing, a cluster is away. It costs nothing, so it is no failed try of the ticket.
var ErrNotStarted = errors.New("the sandbox did not start")

// final is an error that another try cannot change.
type final struct{ error }

func (f final) Unwrap() error { return f.error }

// Final marks an error that comes back with every try, such as a mistake in the settings, so that
// the router does not try the step again. The text stays the same.
func Final(err error) error {
	if err == nil {
		return nil
	}
	return final{err}
}

// IsFinal reports whether err, or an error in it, is marked with Final.
func IsFinal(err error) bool { return errors.As(err, new(final)) }

// Cleaner is a sandbox that can remove what a killed router left behind for its data folder.
type Cleaner interface{ Clean() error }

// AfterRun holds what providers give back when all routes had their turn.
var AfterRun []func()

type OpenIn struct {
	Repo, Base, Branch, Title, Body string
	DependsOn                       []string // addresses of requests that must merge first
	Draft                           bool     // the forge must not offer to merge it yet
	PatchSHA256                     string
	Evidence                        []contract.Evidence
}

type Request struct{ ID, URL, Head string }

type RequestState struct {
	State     string // open, merged, closed
	Head      string
	CI        string // none, pending, passed, failed
	Approvals []string
	CILog     string

	Conflict bool      // it cannot merge, because the base branch has other changes in the same place
	MergedAt time.Time // zero when the forge does not say it
	MergedBy string    // the login, never an e-mail address; empty when the forge does not say it

	Base string // the branch that it merges into; empty when the forge does not say it

	// Only a Guarded forge fills these.
	Checks  []string // the name of every check that the forge shows for this commit, also of a skipped one
	Against []string // who asked for changes and did not take it back, on whatever commit
	Barred  string   // why the rules of the forge do not allow the merge now
}

// Guarded is an optional part of a Forge. Without it nothing merges before it has earned trust.
type Guarded interface {
	// Server is the address whose accounts MayWrite knows.
	Server() string
	// MayWrite reports whether this account may push to repo today.
	MayWrite(ctx context.Context, repo, login string) (bool, error)
	// Approve gives an approving review for exactly this commit from the second account of the
	// connection, and returns its name. Without a second account it does nothing.
	Approve(ctx context.Context, repo, id, head string) (by string, err error)
	// MainCI returns the CI result of the commit that a merged request put on its base branch:
	// none, pending, passed or failed.
	MainCI(ctx context.Context, repo, id string) (state, link string, err error)
}

// Noter is an optional part of a Forge. Without it a request does not show what only one of two reviews found.
type Noter interface {
	// Note writes a comment on a request and changes nothing else. It writes nothing when the same comment is
	// there already, because the answer to an earlier call can get lost.
	Note(ctx context.Context, repo, id, text string) error
}

// BotRequests is an optional part of a Forge. Without it the setting `bots` of a route finds nothing.
type BotRequests interface {
	// BotRequests returns the open requests of repo itself, not of a fork, whose author is exactly one of
	// these accounts and whose CI failed. With an error it returns those that it could read.
	BotRequests(ctx context.Context, repo string, accounts []string) ([]BotRequest, error)
}

// BotRequest is a request that a bot opened. Its texts come from strangers, so they are data only.
type BotRequest struct {
	Request
	Author, Title, Body string
	Branch, Base        string
	CILog               string
}

// TextReader is an optional part of an Intake: the hash of the text that the ticket has now.
type TextReader interface {
	TextNow(ctx context.Context, t contract.Ticket) (string, error)
}

// Landing says whether and how a request came to its base branch. A forge can offer it with the
// method Landed(ctx, repo, id). Commits and dates in git alone do not tell: a squash next to a later
// change looks like another change, and a fast-forward keeps the dates of the day it was written.
type Landing struct {
	State  string    // open, merged, closed
	Commit string    // the newest commit that the merge put on the base branch
	Base   string    // the commit that the request starts from, empty when the forge does not say it
	Head   string    // the last commit of the request
	At     time.Time // when it was merged
}

// Check judges a patch. Features 6 (tests), 7 (review_agent) and 8 (deeper_checks) have this form.
type Check interface {
	Check(ctx context.Context, in CheckIn) ([]contract.Evidence, contract.Usage, error)
}

// Together is an optional part of a provider of tests: it runs the acceptance checks of a plan once
// with the patched copies of all its repos side by side.
type Together interface {
	// Together takes one entry for each repo and returns the evidence for each, in the same order. It
	// stops after the first check that failed. The name of each piece of evidence comes from OfRepo.
	Together(ctx context.Context, repos []CheckIn) ([][]contract.Evidence, contract.Usage, error)
}

// Counter is an optional part of a provider of tests: it says how many tests the packs find in a repo as it is
// now. Without it nobody knows whether a new project has a test. An external program does not have it.
type Counter interface {
	// Count runs each test command of a pack that counts its passed tests, on the last commit of in.Clone. It
	// needs Clone, Packs, Image and Sandbox. A pack that does not fit the repo has no entry.
	Count(ctx context.Context, in CheckIn) ([]Counted, error)
}

// Counted is the end of one test command.
type Counted struct {
	Pack, Test   string
	Exit, Passed int
	// Files are the patterns of the test files of the pack. Empty: a new test file does not change the count.
	Files []string
}

// Solver is an optional part of a provider of tests: it says whether the target branch does what a plan wants
// although nobody carried the plan out. Without it no ticket counts as solved by another one. An external program
// does not have it.
type Solver interface {
	// Solved runs each acceptance check of the plan on the last commit of in.Clone and on the commit before, which is
	// in the clone too. It stops after the first check that fails on the last commit. It needs Clone, Plan, Image and Sandbox.
	Solved(ctx context.Context, in CheckIn, before string) ([]Compared, error)
}

// Prober is an optional part of a provider of tests: it tries the acceptance checks of a plan before there is a change.
// Without it nobody knows before the writer starts whether a check proves something. An external program does not have it.
type Prober interface {
	// Probe runs each acceptance check on the last commit of each Clone and, when it passes there, with nonsense in
	// every file and in an empty folder. It takes one entry for each repo and returns one list for each, with the
	// checks of its plan in their order. together says that the checks run with all repos side by side. An entry needs
	// Repo, Clone, Plan, Image and Sandbox. Results are kept, so that a later Check or Together on the same base does
	// not run the same again.
	Probe(ctx context.Context, repos []CheckIn, together bool) ([][]Probed, error)
}

// Probed is one acceptance check before there is a change. Empty says why it proves nothing; without a text it can fail.
type Probed struct{ Check, Empty string }

// Compared is one acceptance check on two commits: Passed, Failed or Unclear on each.
type Compared struct {
	Check  string `json:"check"`
	Before string `json:"before"`
	Now    string `json:"now"`
}

// The ends of a check in Compared. Unclear: it ran out of time or memory twice.
const (
	Passed  = "passed"
	Failed  = "failed"
	Unclear = "unclear"
)

// OfRepo names an acceptance check that ran with all repos of a plan together. The reason of a job
// repeats the name, so the results can say which repo failed.
func OfRepo(repo, check string) string { return "plan of " + repo + ": " + check }

type CheckIn struct {
	Job         string
	Ticket      contract.Ticket
	Plan        contract.Plan
	Repo        string
	Clone       string // HEAD is the base; the patch is staged and in the working tree
	Patch       []byte
	Packs       []string
	Image       string
	WriterModel string
	Sandbox     Sandbox
	Models      Models
	// Apart says that the acceptance checks of the plan run later, with all repos together.
	Apart bool
	// Baseline says that the change is the first test of a new project, so a test that cannot fail is refused.
	// External programs do not get it.
	Baseline bool
	// Before is the evidence of the checks that ran before this one. External programs do not get it.
	Before []contract.Evidence
	// Approved is the earlier approval of a change in which a merge conflict was solved since. Nil: the change is
	// judged as a whole. External programs do not get it.
	Approved *Approved
}

// Approved says what a review approved and what is different now. Outside of the files in conflict the change adds
// and removes the same lines as before.
type Approved struct {
	Patch     []byte
	Findings  string   // the log of that review
	Different []byte   // from the approved state to the one of now, in the files of the change
	Conflict  []string // the files that were in conflict
	Target    []string // the other files that the target branch changed since
}

// Doubted is the end of a line in the log of a review whose finding a second review did not share.
const Doubted = " (minor, because a second review did not agree)"

// Memory returns lessons for a repo (feature 10).
type Memory interface {
	Recall(ctx context.Context, repo string, t contract.Ticket) ([]Lesson, error)
}

type Lesson struct{ Path, Text string }

// Gates decides who may do what, and what happens to an open request (feature 11).
type Gates interface {
	Authorize(r AuthRequest) Decision
	// Approved says whether work may start on this plan of this ticket. Wait means that a person has to decide.
	Approved(ctx context.Context, t contract.Ticket, p contract.Plan) (Decision, error)
	// Opened records or makes the merge decision. level comes from the config and is already
	// lowered for protected classes.
	Opened(ctx context.Context, o Opened) (Decision, error)
}

type AuthRequest struct{ Actor, Role, Action, Job, Requester, Class string }

type Decision struct {
	Allow  bool   `json:"allow"`
	Wait   bool   `json:"wait,omitempty"`
	Reason string `json:"reason"`
	Policy string `json:"policy"`

	// Person says that a person has to merge the request that was asked about. False: a machine may, or nobody
	// knows. The log does not get it.
	Person bool `json:"-"`
}

// What the reason of an approval begins with when no person looked at the plan.
const (
	ByRule   = "by rule: "
	ByItself = "approved automatically: " // the project works without a person
)

// NoPerson says that no person approved the plan, so another plan may take its place.
func (d Decision) NoPerson() bool {
	return d.Allow && (strings.HasPrefix(d.Reason, ByRule) || strings.HasPrefix(d.Reason, ByItself))
}

type Opened struct {
	Job, Repo, Class, Level string
	Request                 Request
	Evidence                []contract.Evidence
	Checks                  []string // names of the acceptance checks of the plan for this repo; each needs a passed entry in Evidence
	Patch                   []byte   // what the request changes; without it nothing merges alone
	Forge                   Forge
}

// Models chooses a model and prices its use (feature 13).
type Models interface {
	// Worker returns the image and the command that run the harness of a role.
	Worker(role string) (Worker, error)
}

// Thinker is an optional part of a provider of model_choice: it puts how hard the model thinks into the command.
// Without it a provider reads the level of a role from Env.Config.Efforts itself.
type Thinker interface {
	// WorkerAt is Worker with a level of the role's harness.
	WorkerAt(role, effort string) (Worker, error)
}

// Way describes a provider of model_choice to people: one way in which roles reach their models.
type Way struct {
	Title string // such as "Through the API, with a key"
	About string // one sentence
	// Estimated says that its dollars are an estimate and that nobody sends a bill for them. The sandbox
	// that Get returns marks the use then, also what the provider books with audit.Report.
	Estimated bool
	// Roles are the only ones that it can work for. Empty: every role.
	Roles []string
	// Sandbox is the sandbox provider that its workers need. Empty: the one of the settings. So one
	// choice is enough, and the checks of a job stay where they were.
	Sandbox string
	// Needs says what is missing before a job can work, one sentence each. Nil: nothing. It must not
	// call a model.
	Needs func(Env) []string
	// Efforts are the levels that `effort` of a role on this way can have, each a plain word in lower case,
	// weakest first. Empty: those of the harness.
	Efforts []string
	// Offers lists the models that a role on this way can have, for example those of a subscription. The panel
	// shows them in place of the lists of the providers, at most 200, and keeps them for an hour. It has 5 seconds,
	// and its error is not shown. Nil: the providers are asked.
	Offers func(context.Context, Env) ([]Offer, error)
}

// Offer is one model that a person can choose.
type Offer struct {
	Name string // as the server calls it
	// Efforts are the levels that the provider reports for it. Nil: it reports nothing. Empty: it has none.
	Efforts []string
}

type Worker struct {
	Image   string
	Command []string
	Model   string // provider and model, for the audit log and for "not the writer's model"
}

// NewEngine makes the external writer of a route from the part of `engine` after "exec:". Package
// engine sets it. The patch it returns passes the same checks as any other.
var NewEngine func(env Env, command string) (Sandbox, error)

type entry struct{ port, name string }

var providers = map[entry]any{}

// Register adds a provider in an init function. For programs outside, the name is "exec".
func Register[T any](port, name string, make func(Env) (T, error)) {
	if !slices.Contains(config.Ports, port) {
		panic("unknown port " + port)
	}
	providers[entry{port, name}] = make
	config.Built[port] = append(config.Built[port], name)
}

// Get makes the configured providers of a port. A port that is off returns none.
func Get[T any](env Env, port string) ([]T, error) {
	f := env.Config.Feature(port)
	if !f.On {
		return nil, nil
	}
	var out []T
	for _, name := range f.Names() {
		p, err := made[T](env, port, name)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// made makes one provider with the settings of its feature.
func made[T any](env Env, port, name string) (p T, err error) {
	key, _, _ := strings.Cut(name, ":")
	make, ok := providers[entry{port, key}].(func(Env) (T, error))
	if !ok {
		return p, fmt.Errorf("feature %s has no provider %q", port, name)
	}
	env.Name, env.Settings = name, env.Config.FeatureOf(port, env.Route).Settings
	if p, err = make(env); err != nil {
		return p, fmt.Errorf("feature %s: %w", port, err)
	}
	return p, nil
}

// One is Get for a port with exactly one provider. ok is false when the port is off.
func One[T any](env Env, port string) (p T, ok bool, err error) {
	all, err := Get[T](env, port)
	if err != nil || len(all) == 0 {
		return p, false, err
	}
	if len(all) > 1 {
		return p, false, fmt.Errorf("feature %s takes one provider", port)
	}
	return byRole(env, all[0]), true, nil
}
