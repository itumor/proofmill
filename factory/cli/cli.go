// Package cli is the proofmill command.
package cli

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	proofmill "github.com/itumor/proofmill"
	"github.com/itumor/proofmill/factory/afterwards"
	_ "github.com/itumor/proofmill/factory/all" // every built-in provider
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/checks"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/intake"
	"github.com/itumor/proofmill/factory/model"
	"github.com/itumor/proofmill/factory/outgoing"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/results"
	"github.com/itumor/proofmill/factory/router"
	temporary "github.com/itumor/proofmill/factory/scratch"
	"github.com/itumor/proofmill/factory/trace"
	"github.com/itumor/proofmill/factory/web"
	"github.com/itumor/proofmill/internal/agent/factoryjob"
	"github.com/itumor/proofmill/internal/orchestrator"
	"github.com/itumor/proofmill/packs"
)

const usage = `usage: proofmill [flags] <command>
  doctor             check the config and every connection
  run                handle every waiting ticket once; --watch keeps running
  again KEY          let the factory solve the merge conflict of a finished request that waits for a person, see
                     wait_with_conflicts; the running run --watch takes it up, and without one a run starts
  stop               no job starts and nothing merges until start; --now ends running jobs too
  start              let a stopped factory work again
  drain              the running run --watch ends soon: each job ends after the step that it is in, and the
                     next run goes on there, without start; --within is the time limit
  alive              fail when the factory gave no sign of life in the last 10 minutes; one that a person stopped is alive
  detect             print the ticket that each entry of --findings would make; writes nothing
  detect --write     write one ticket for a cause that stopped or repeated three jobs in 7 days, when features.detect.on is true
  audit checkpoint   print the position to store outside this machine
  audit verify       check the log against --seq and --hash
  restore DIR        with --check: verify the backup folder DIR and list what a restore would copy; it writes nothing
  tasks check FILE   check draft tasks for one objective and print their order; it writes no ticket
  bench compare --threshold PERCENT BEFORE AFTER
                     compare two saved outputs of go test -bench -benchmem
  cleanup            list the branches that are left of closed requests; deletes nothing
  version            print the version of this program`

// Engine starts the orchestrator with its own arguments and returns its exit code.
type Engine func(ctx context.Context, args []string, stdout, stderr io.Writer) int

// Main runs the command and returns the exit code.
func Main(ctx context.Context, args []string, engine Engine) int {
	if err := run(ctx, args, engine); err != nil {
		fmt.Fprintln(os.Stderr, proofmill.Name+":", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string, engine Engine) error {
	fs := flag.NewFlagSet(proofmill.Name, flag.ExitOnError)
	file := fs.String("config", "factory.yaml", "config file")
	role := fs.String("role", "operator", "role of the person at this terminal; it prevents mistakes and is no security boundary, the login of the panel is")
	unsafe := fs.Bool("unsafe", false, "allow sandbox, gates or audit to be off; every page and report then says so")
	data := fs.String("data", "data", "folder for the database and the audit log")
	offline := fs.Bool("offline", false, "doctor: skip the live checks")
	seq := fs.Int("seq", 0, "audit verify: record number of the checkpoint")
	hash := fs.String("hash", "", "audit verify: hash of the checkpoint")
	watch := fs.Bool("watch", false, "run: keep running until somebody ends it, and merge where a project allows it")
	every := fs.Duration("every", time.Minute, "run --watch: the pause between two rounds, and between two looks for new tickets while a job works")
	end := fs.Bool("now", false, "stop: end the running jobs too, and the next start goes on with them")
	limit := fs.Duration("within", 30*time.Minute, "drain: after this time the run ends in any case, also when a step still works")
	threshold := fs.String("threshold", "", "bench compare: growth in `percent` above which a benchmark is marked; it has no default")
	findings := fs.String("findings", "", "detect: JSON file with a list of findings, each with source, title and an optional body")
	write := fs.Bool("write", false, "detect: write one ticket for a cause that comes back, at most one a day; not together with --findings")
	queue := fs.Bool("queue", false, "autonomy: only print the open requests of each repo in their order and why each one waits; merges nothing")
	check := fs.Bool("check", false, "restore: only check the backup and list its files; restoring itself is not in this version")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, usage)
		for _, name := range slices.Sorted(maps.Keys(command.All)) {
			fmt.Fprintf(os.Stderr, "  %-18s %s\n", name, command.All[name].Help)
		}
		fmt.Fprintln(os.Stderr, "flags:")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	// Flags may also stand behind our own commands. Without this they would be ignored in silence.
	cmd, what, path := fs.Arg(0), "", ""
	if slices.Contains([]string{"doctor", "run", "audit", "stop", "start", "drain", "detect", "tasks", "cleanup", "restore", "alive", "again"}, cmd) {
		rest := fs.Args()[1:]
		if (cmd == "audit" || cmd == "tasks") && len(rest) > 0 {
			what, rest = rest[0], rest[1:]
		}
		if cmd == "tasks" || cmd == "restore" || cmd == "again" { // flags may stand before and behind the file, the folder or the key
			fs.Parse(rest)
			if rest = fs.Args(); len(rest) > 0 {
				path, rest = rest[0], rest[1:]
			}
		}
		if fs.Parse(rest); fs.NArg() > 0 {
			return fmt.Errorf("%s does not know %q", cmd, fs.Arg(0))
		}
	}

	var saved []string
	if cmd == "bench" { // flags may stand before, between and behind the files
		for rest := fs.Args()[1:]; len(rest) > 0; {
			fs.Parse(rest)
			if rest = fs.Args(); len(rest) > 0 {
				saved, rest = append(saved, rest[0]), rest[1:]
			}
		}
		if len(saved) > 0 {
			what, saved = saved[0], saved[1:]
		}
	}

	// The flag turns a command that merges into one that reads. So every spelling of it behind the command
	// counts, also with a value, and nothing there turns it off again.
	reads := cmd == "autonomy" && (*queue || slices.ContainsFunc(fs.Args()[1:], func(arg string) bool {
		name, _, _ := strings.Cut(arg, "=")
		return name == "--queue" || name == "-queue"
	}))
	if reads {
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return err
		}
		if fs.NArg() > 0 {
			return fmt.Errorf("%s does not know %q", cmd, fs.Arg(0))
		}
	}

	logFile := audit.File(*data)
	policy.Unsafe = *unsafe
	changes := config.ChangesFile(*data)
	recent := newest(logFile)
	again := func() (*config.Config, error) {
		c, err := config.Load(*file, changes)
		if err != nil {
			return nil, err
		}
		c.Unsafe = *unsafe
		if c.WantsDark() { // the file asks for it, and the log says whether it may
			recs, err := recent()
			if err != nil {
				fmt.Fprintln(os.Stderr, "the audit log cannot be read, so no project runs without people:", err)
			} else {
				autonomy.Darken(c, recs, time.Now())
			}
		}
		return c, nil
	}
	load := func() (*config.Config, error) {
		c, err := again()
		if err != nil {
			return nil, err
		}
		if w := policy.Warning(c); w != "" {
			fmt.Fprintln(os.Stderr, w)
		}
		return c, nil
	}
	start := func(ctx context.Context, c *config.Config, actor, role string) error {
		if p := c.Problems(); len(p) > 0 {
			return fmt.Errorf("the config has problems, run doctor: %s", p[0])
		}
		return jobs(ctx, c, again, *data, logFile, actor, role, engine)
	}

	switch cmd {
	case "doctor":
		c, err := load()
		if err != nil {
			return err
		}
		return doctor(ctx, c, *data, *offline)
	case "run":
		c, err := load()
		if err != nil {
			return err
		}
		if err := mayStart(c, actor(), *role); err != nil {
			return err
		}
		if !*watch {
			return start(ctx, c, actor(), *role)
		}
		if p := c.Problems(); len(p) > 0 {
			return fmt.Errorf("the config has problems, run doctor: %s", p[0])
		}
		return keep(ctx, c, again, *data, logFile, actor(), *role, engine, *every)
	case "again":
		if path == "" {
			return errors.New("again needs the key of one ticket, for example: again acme-app-7")
		}
		if _, err := os.Stat(logFile); err != nil { // a wrong folder would get a log
			return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
		}
		c, err := load()
		if err != nil {
			return err
		}
		if taken, err := startAgain(c, *data, logFile, actor(), *role, path); err != nil || taken {
			return err
		}
		return start(ctx, c, actor(), *role)
	case "stop", "start", "drain":
		c, err := again()
		if err != nil { // a file with a mistake must not keep anybody from stopping
			fmt.Fprintln(os.Stderr, "the settings cannot be read:", err)
			c = &config.Config{}
		}
		if cmd == "drain" {
			return drain(c, *data, logFile, actor(), *role, *limit)
		}
		return order(c, *data, logFile, cmd, actor(), *role, *end)
	case "alive": // without the settings, because a mistake in them is no reason to start the program again
		return alive(*data)
	case "detect":
		c, err := load()
		if err != nil {
			return err
		}
		if !*write {
			return detect(c, *findings)
		}
		if *findings != "" {
			return errors.New("detect --write does not take --findings in this version, and nothing was written")
		}
		return writeOwn(ctx, c, *data, logFile, actor(), *role)
	case "restore":
		if !*check {
			return errors.New("restore only works with --check in this version, and nothing was changed")
		}
		if path == "" {
			return errors.New("restore --check needs the backup folder")
		}
		return checkBackup(path, *data)
	case "audit":
		if _, err := os.Stat(logFile); err != nil { // an empty log would look like a valid answer
			return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
		}
		switch what {
		case "checkpoint":
			log, err := audit.Open(logFile)
			if err != nil {
				return err
			}
			n, h := log.Checkpoint()
			fmt.Printf("--seq %d --hash %s\n", n, h)
			return nil
		case "verify":
			if *seq < 1 || *hash == "" {
				return fmt.Errorf("audit verify needs --seq and --hash from a stored checkpoint")
			}
			bad, problem, err := audit.Verify(logFile, *seq, *hash)
			if err != nil {
				return err
			}
			if problem != "" {
				return fmt.Errorf("record %d was %s", bad, problem)
			}
			fmt.Println("valid")
			return nil
		}
	case "cleanup":
		if _, err := os.Stat(logFile); err != nil { // without the log nothing would look left behind
			return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
		}
		c, err := load()
		if err != nil {
			return err
		}
		return cleanup(ctx, command.Env{Config: c, Data: *data, Actor: actor(), Role: *role, File: *file, Load: again})
	case "tasks":
		if what == "check" {
			if path == "" {
				return errors.New("tasks check needs a file with an objective and its tasks")
			}
			c, err := load()
			if err != nil {
				return err
			}
			return checkTasks(c, path)
		}
	case "bench":
		if what == "compare" {
			return compareBench(saved, *threshold)
		}
	}
	if reads {
		c, err := load()
		if err != nil {
			return err
		}
		return waiting(c, *data)
	}
	if extra, ok := command.All[cmd]; ok {
		if cmd == "autonomy" { // it merges
			if err := control.Check(*data); err != nil {
				return err
			}
		}
		c, err := &config.Config{}, error(nil)
		if !extra.NoConfig { // the current folder can be a repo that nobody trusts, with a factory.yaml of its own
			c, err = load()
		}
		if cmd == "open" {
			c, err = &config.Config{}, nil // it only needs the data folder
		}
		if cmd == "kit" && slices.Equal(fs.Args()[1:], []string{"guide"}) {
			c, err = &config.Config{}, nil // it says how to write the first config
		}
		if err != nil && cmd == "panel" { // it is the place to take back changes that do not fit any more
			if plain, err2 := config.Load(*file); err2 == nil {
				fmt.Fprintln(os.Stderr, "panel: no run can start:", err)
				plain.Unsafe = *unsafe
				c, err = plain, nil
			}
		}
		if err != nil && cmd == "panel" && config.Missing(*file) {
			c, err = nil, nil // with --local it writes the first one
		}
		if err != nil {
			return err
		}
		web.Start = func(ctx context.Context, actor, role string) error {
			c, err := again() // somebody may have changed a project since the panel started
			if err != nil {
				return err
			}
			return start(ctx, c, actor, role)
		}
		web.Doctor = func(ctx context.Context, e command.Env, n int) []string {
			return problems(ctx, e.Config, e.Data, false, n)
		}
		web.Notes = func(ctx context.Context, e command.Env, n int) []string {
			return untested(ctx, e.Config, e.Data, false, n)
		}
		e := command.Env{Config: c, Data: *data, Actor: actor(), Role: *role, File: *file, Load: again}
		if cmd != "autonomy" {
			return extra.Run(ctx, e, fs.Args()[1:])
		}
		return sweep(ctx, e, extra.Run, fs.Args()[1:])
	}
	fs.Usage()
	if cmd == "" {
		return fmt.Errorf("unknown command")
	}
	if what != "" {
		return fmt.Errorf("unknown command %q", cmd+" "+what)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

// newest returns what reads the audit log, and reads it again only after it has grown: a run asks for its
// settings every few seconds.
func newest(file string) func() ([]audit.Record, error) {
	var mu sync.Mutex
	var recs []audit.Record
	size := int64(-1)
	return func() ([]audit.Record, error) {
		mu.Lock()
		defer mu.Unlock()
		info, err := os.Stat(file)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		} else if err != nil {
			return nil, err
		}
		if info.Size() == size {
			return recs, nil
		}
		read, err := audit.Read(file)
		if err != nil {
			return nil, err
		}
		recs, size = read, info.Size()
		return recs, nil
	}
}

// cleanup prints one line for each branch that is left of a closed request. It only reads.
func cleanup(ctx context.Context, e command.Env) error {
	list, err := afterwards.Cleanup(ctx, e)
	for _, b := range list {
		state, why := "candidate", ""
		if b.Kept != "" {
			state, why = "kept", "  "+b.Kept
		}
		fmt.Printf("%-9s  %s  %s  %s%s\n", state, b.Repo, b.Branch, b.URL, why)
	}
	if err != nil {
		return fmt.Errorf("not every branch could be looked at: %w", err)
	}
	return nil
}

// checkTasks prints one line for each draft task of a file. It only reads.
func checkTasks(c *config.Config, file string) error {
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	tasks, err := intake.Tasks(text, c.Routes)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	for i, t := range tasks {
		after := "-" // no key looks like this
		if len(t.After) > 0 {
			after = strings.Join(t.After, ", ")
		}
		fmt.Printf("%d  %s  %s  waits for: %s\n", i+1, t.Key, t.Repo, after)
	}
	return nil
}

// compareBench prints one line for each benchmark of two saved outputs, and fails when one of them grew by more
// than the threshold. It only reads.
func compareBench(files []string, threshold string) error {
	if len(files) != 2 {
		return fmt.Errorf("bench compare needs two files, the output before and after the change, not %d", len(files))
	}
	if threshold == "" {
		return errors.New("bench compare needs --threshold, the growth in percent above which a benchmark is marked")
	}
	percent, err := strconv.ParseFloat(threshold, 64)
	if err != nil {
		return fmt.Errorf("--threshold %q is no percentage, write a number such as 10", threshold)
	}
	var sides [2][]checks.Bench
	for i, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if sides[i], err = checks.ParseBench(string(text)); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	lines, marked, err := checks.CompareBench(sides[0], sides[1], percent)
	if err != nil {
		return err
	}
	for _, l := range lines {
		fmt.Println(l)
	}
	if marked > 0 {
		return fmt.Errorf("%d of %d benchmarks grew by more than %s percent; timing is noisy, so a person decides", marked, len(lines), threshold)
	}
	return nil
}

// detect prints the ticket that each finding would make. It works also while features.detect.on is
// false, because it writes nothing.
func detect(c *config.Config, file string) error {
	if file == "" {
		return errors.New("detect needs --findings with a JSON file")
	}
	list, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	tickets, err := intake.Detect(list, intake.Sources(c.Feature("detect").Settings))
	for _, t := range tickets {
		fmt.Printf("%s  %s\n", t.Key, t.Title)
	}
	return err
}

// writeOwn writes a ticket for a cause that comes back, or says why it does not.
func writeOwn(ctx context.Context, c *config.Config, data, logFile, who, role string) error {
	if !c.Feature("detect").On {
		return errors.New("nothing was written, because features.detect.on is not true")
	}
	if err := control.Check(data); err != nil {
		return err
	}
	if err := mayStart(c, who, role); err != nil {
		return err
	}
	if p := c.Problems(); len(p) > 0 {
		return fmt.Errorf("the config has problems, run doctor: %s", p[0])
	}
	if !c.Feature("audit").On {
		return errors.New("detect --write needs the feature audit, whose log holds the causes and the limit of a day")
	}
	if _, err := os.Stat(logFile); err != nil { // an empty log would look like a valid answer
		return fmt.Errorf("there is no audit log here, so name the data folder with --data: %w", err)
	}
	// Two of these at once could both find that today has no ticket. A run may work meanwhile.
	lock, err := os.OpenFile(filepath.Join(data, "detect.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return fmt.Errorf("another detect --write works with the data folder %s", data)
	}
	log, err := audit.Open(logFile)
	if err != nil {
		return err
	}
	said, err := intake.WriteOwn(ctx, c, log, who, time.Now())
	for _, l := range said {
		fmt.Println(l)
	}
	return err
}

// mayStart asks the policy whether somebody with this role may start work.
func mayStart(c *config.Config, who, role string) error {
	p, err := policy.Load(c)
	if err != nil {
		return err
	}
	if d := p.Authorize(ports.AuthRequest{Actor: who, Role: role, Action: "start"}); !d.Allow {
		return errors.New("refused: " + d.Reason)
	}
	return nil
}

// startAgain records that a person wants the merge conflict of a finished request solved. done says that no run has to
// start for it: nothing waits for a person, or the running factory takes it up.
func startAgain(c *config.Config, data, logFile, who, role, key string) (done bool, err error) {
	if err := mayStart(c, who, role); err != nil {
		return false, err
	}
	if err := control.Check(data); err != nil {
		return false, err
	}
	log, err := audit.Open(logFile)
	if err != nil {
		return false, err
	}
	recs, err := log.Records()
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(recs, func(r audit.Record) bool { return r.Job == key }) {
		return false, audit.Missing(recs, key, "record")
	}
	n, err := router.StartAgain(log, c, who, key)
	if err != nil {
		return false, err
	}
	if n == 0 {
		fmt.Printf("%s has no merge conflict that waits for a person, so nothing changed.\n", key)
		return true, nil
	}
	if control.Watching(data) == nil {
		return false, nil
	}
	fmt.Printf("The running factory solves the merge conflict of %s in its next look at the open requests.\n", key)
	return true, nil
}

// sweep is the command autonomy. A look that knows a stop and the newest switches does the merges, and
// then the command itself, with no level at which it merges, prints how far each class is.
func sweep(ctx context.Context, e command.Env, show func(context.Context, command.Env, []string) error, args []string) error {
	if err := command.None(args); err != nil {
		return err
	}
	if err := mayStart(e.Config, e.Actor, e.Role); err != nil {
		return err
	}
	did, err := afterwards.Merge(ctx, e)
	for _, l := range did {
		fmt.Println(l)
	}
	quiet := *e.Config
	quiet.Routes = slices.Clone(quiet.Routes)
	for i := range quiet.Routes {
		quiet.Routes[i].Autonomy, quiet.Routes[i].AutoMode, quiet.Routes[i].Mode = "shadow", false, ""
	}
	e.Config = &quiet
	return errors.Join(err, show(ctx, e, nil), control.Check(e.Data))
}

// waiting is the command autonomy with --queue. It reads the config and the audit log, asks no forge and
// writes nothing, so it also works while the factory is stopped.
func waiting(c *config.Config, data string) error {
	if !c.Feature("gates").On || !c.Feature("audit").On {
		return errors.New("autonomy needs the features gates and audit")
	}
	if _, err := os.Stat(data); err != nil { // an empty queue would look like a valid answer
		return fmt.Errorf("there is no data folder here, so name it with --data: %w", err)
	}
	recs, err := audit.Read(audit.File(data))
	if err != nil {
		return err
	}
	state := autonomy.Replay(recs, false)
	var seen []config.Route // one for each repo, because several projects can write to the same one
	for _, r := range c.Routes {
		for _, repo := range r.To.Repos {
			one := r
			one.To.Repos = []string{repo}
			if slices.ContainsFunc(seen, func(o config.Route) bool { return autonomy.Shared(c, o, one) }) {
				continue
			}
			seen = append(seen, one)
			fmt.Printf("%s on %s\n", repo, r.To.Connection)
			n := 0
			for _, u := range state.Units {
				if u.Done || !(autonomy.Sweeper{Config: c, Route: one}).Here(u) {
					continue
				}
				n++
				why := strings.Join(strings.Fields(router.Visible(why(c, state, u))), " ") // a forge or a tool wrote a part of it
				fmt.Printf("  %d  %s  request %s  waits: %s\n", n, u.Job, u.ID, why)
			}
			if n == 0 {
				fmt.Println("  nothing waits")
			}
		}
	}
	return nil
}

// why says what an open request waits for, as far as the log knows it.
func why(c *config.Config, state autonomy.State, u *autonomy.Unit) string {
	i := slices.IndexFunc(c.Routes, func(r config.Route) bool { return autonomy.RouteID(c, r) == u.Route })
	switch {
	case u.Second == nil && (u.Level == "propose" || slices.Contains(c.Protected(), u.Class)):
		return autonomy.Always(u.Class, u.Place)
	case u.Siblings != 1:
		return fmt.Sprintf("the job has %d requests, and only a person can merge them together", u.Siblings)
	case i < 0:
		return "its project has other settings now or is gone, so a person merges it"
	case !u.Ready:
		return "its job has not ended"
	}
	r := c.Routes[i]
	level := r.Level(u.Class, c.Protected())
	atOnce := u.Level == "auto_now" && level == "auto_now"
	if u.Second != nil {
		if atOnce = r.MayMerge() == 2; !atOnce {
			return fmt.Sprintf("class %q needs a person, because its project does not merge at once", u.Class)
		}
	}
	if atOnce || u.Level != "shadow" && level == "auto" { // only these merge without a person
		off := state.Holds(c, r, u)
		switch {
		case u.Failed():
			return "the forge refused the merge too often, so a person merges it"
		case r.MayMerge() == 2 && off != nil:
			return "merging without a person is off for this project " + state.Until(c, r) + ": " + off.Why
		case u.Ours:
			return "the factory tried to merge it, and the log shows no success yet"
		}
	}
	switch {
	case atOnce && state.Early(c, u):
		return "it was open before an admin turned the dark on, so a person merges it"
	case atOnce && u.Held != "":
		return u.Held
	case !u.Green:
		return "not every check of the factory passed: " + u.Why
	case atOnce:
		return "no decision yet, the next look at the forge makes it"
	case u.Would == nil:
		return "no decision yet, the CI of the forge has not finished or nobody has looked since"
	case !*u.Would:
		return "the CI of the forge failed"
	case u.Level == "shadow" || level != "auto":
		return "a person merges it, because the level is " + level + " and was " + u.Level + " when it was opened"
	}
	if t := state.Trust[u.Key]; !t.Unlocked() {
		return fmt.Sprintf("a person merges it until class %s is unlocked: %d of %d right predictions, practised revert: %t", u.Class, t.Streak, autonomy.Needed, t.Practised)
	}
	return "the next look merges it when the CI and the policy still allow it"
}

// actor is the person at this terminal.
func actor() string {
	if u, err := user.Current(); err == nil {
		return "local:" + u.Username
	}
	return "local"
}

// idle ends the turn of a route. The orchestrator waits for ever for a ticket that the tracker lists
// and does not let it read, and the other routes would wait with it.
var idle = 5 * time.Minute

// jobs does one round.
func jobs(ctx context.Context, c *config.Config, load func() (*config.Config, error), data, logFile, who, role string, engine Engine) error {
	if err := control.Check(data); err != nil {
		return err
	}
	now, free, err := begin(c, load, data, logFile, who)
	if err != nil {
		return err
	}
	defer free()
	defer renew(ctx, now, data)()
	// A run that fails at its start must not renew the sign, so only the orchestrator and the waiting in round give it.
	ctx = signing(ctx, func() error { return control.Sign(data) })
	_, err = round(ctx, now, data, role, engine, false)
	if p := (*control.Pause)(nil); errors.As(err, &p) {
		sign(ctx) // it waits on purpose
	}
	return err
}

// begin takes the data folder for this process.
func begin(c *config.Config, load func() (*config.Config, error), data, logFile, who string) (now *running, free func(), err error) {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return nil, nil, err
	}
	// Two runs would write one audit log and one database. The kernel frees the lock after a crash.
	lock, err := os.OpenFile(filepath.Join(data, "run.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, err
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		err = fmt.Errorf("another run works with the data folder %s", data)
	} else {
		err = upgrade(data)
	}
	log := audit.Discard()
	if err == nil && c.Feature("audit").On {
		log, err = audit.Open(logFile)
	}
	if err != nil {
		lock.Close()
		return nil, nil, err
	}
	return &running{c: c, load: load, log: log, who: who, told: map[string]string{}}, func() { lock.Close() }, nil
}

// round hands each route to the orchestrator, one after the other, and says how many tickets it saw.
// With watch it is one of many: it merges too, and prints only what is new.
// With watch, tickets that come while a job works join the round, see joins, and those that wait for another ticket
// are asked again, see asks.
// With side_by_side, all routes work at the same time instead, see side.
func round(ctx context.Context, now *running, data, role string, engine Engine, watch bool) (total int, err error) {
	c, log, who := now.newest(), now.log, now.who
	clean(c, data)
	if err := trace.Sweep(data, int(c.Limit("transcript_days"))); err != nil {
		fmt.Fprintln(os.Stderr, "old transcripts could not be removed:", err)
	}
	gone, err := scratch(data)
	if err != nil {
		return 0, err
	}
	defer gone()
	defer func() {
		for _, f := range ports.AfterRun {
			f()
		}
	}()
	var mine []string
	defer func() { // after the last look at the requests
		if watch && len(mine) == 0 {
			return // a round without news, and there is one each minute
		}
		if recs, err := log.Records(); err == nil {
			results.People(os.Stderr, results.Of(recs, c, time.Now()), mine, time.Now())
		}
	}()
	defer followMerges(ctx, command.Env{Config: c, Data: data, Actor: who, Role: role, Load: now.load}, watch, func() bool { return total > 0 })()
	// A pause ends the round below, before any route. followMerges has looked at the open requests of all routes
	// by then, and merged where a project allows it, and the next round does so again. What a route would do
	// besides, a merge conflict or the update of a bot, is a job of its own and waits like every new job.
	var breaker *control.Guard
	if f := c.Feature("breaker"); f.On {
		breaker = &control.Guard{Breaker: control.BreakerOf(f.Settings), Log: log, Data: data, Who: who}
		if err := errors.Join(breaker.Recover(), breaker.May()); err != nil {
			return 0, err
		}
	}
	bad, seen := 0, &sync.Map{}
	first, _ := log.Checkpoint()
	var order atomic.Pointer[control.Drain] // a job that is left behind at the time limit still has to know it
	draining := func() error {
		if d := control.Draining(data); watch && d != nil {
			order.Store(d)
		}
		if d := order.Load(); d != nil {
			return d
		}
		return nil
	}
	var tested *lessons
	if watch {
		tested = learn(ctx, now, c, data, role)
	}
	defer tested.end()        // before the folders of the round go away
	ordered := func() error { // a person wants no job of any project to start
		if err := control.Check(data); err != nil {
			return err
		}
		return draining()
	}
	paused := func() error {
		if breaker != nil {
			return breaker.May()
		}
		return nil
	}
	shared, printing := router.NewShared(len(c.Routes)), sync.Mutex{}
	one := func(ctx context.Context, i int, s *side, l *lane) error { // without s, the route has its turn alone
		dir, joined := filepath.Join(data, c.Folder(i)), false
		if s != nil {
			repos := c.Routes[i].To.Repos
			defer func() { // whatever ends the turn early, the other projects must not wait for this one
				if !joined {
					shared.Without(dir, repos)
				}
			}()
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		c := now.newest()
		route := c.Routes[i]
		r, err := router.New(c, route, log, who, role, dir)
		if err != nil {
			return err
		}
		if s != nil {
			shared.Join(r)
			joined = true
		}
		r.Newest = now.newest
		most := func() int { return places(now.newest()) }
		looks := places(c) // each look asks for the running jobs of a project
		if s != nil {
			most = func() int { return l.most(now.newest()) }
			looks *= len(c.Routes)
		}
		flow, err := workflowOf(c, r.Intake, dir, most(), looks)
		if err != nil {
			return err
		}
		r.Seen, r.Trace = seen, data
		g := &gate{Router: r, may: func() error {
			if err := ordered(); err != nil {
				return err
			}
			if !now.newest().Routes[i].SameSwitches(route) {
				return errSwitched
			}
			return paused()
		}, places: most, breaker: breaker, spare: tested.place(), side: s, lane: l}
		r.Rest, r.Drain, r.GoesOn = g.rest, draining, g.goesOn
		ticked := false // the orchestrator started
		hooks := orchestrator.Hooks{First: afterwards.Urgent, Sign: func() {
			ticked = true
			sign(ctx)
		}}
		if watch {
			hooks.Waits, hooks.Ask = r.Waits, asks(now, g, data)
		}
		turn, end := context.WithCancel(ctx)
		defer end()
		extra := g.extra
		if s != nil {
			s.enter(l, g)
			if watch {
				hooks.Again, hooks.Full = s.joins(g, r.Intake), true
			}
			hooks.Polled = func(running int, waiting []string) { s.polled(l, running, waiting) }
			turn = factoryjob.WithRunner(orchestrator.WithHooks(turn, hooks), g)
			extra = func() int { return g.extra() + most() - places(now.newest()) }
		} else {
			tested.place().turn(g, false)
			defer tested.place().turn(nil, false)
			if watch {
				hooks.Again = joins(now, g, r.Intake, len(c.Routes) > 1)
			}
			factoryjob.Active = g
			orchestrator.First, orchestrator.Again, orchestrator.Sign = hooks.First, hooks.Again, hooks.Sign
			orchestrator.Waits, orchestrator.Ask = hooks.Waits, hooks.Ask
		}
		stuck := false
		over := make(chan struct{})
		go func() {
			defer close(over)
			for start := time.Now(); ; {
				select {
				case <-turn.Done():
					return
				case <-time.After(min(idle/20, glance)):
				}
				if o := control.Stopped(data); o != nil {
					if g.shut(o); o.Now {
						end()
					}
				}
				if d := draining(); d != nil {
					if g.drain(d); g.idle() { // the jobs that rest have nothing to finish
						end()
					}
				}
				if g.empty() {
					end()
				}
				if g.waits() { // it waits for a place of another project, and not for the tracker
					start = time.Now()
				}
				if r.Idle(start) > idle {
					stuck = true
					end()
				}
			}
		}()
		followed := make(chan struct{})
		go func() {
			defer close(followed)
			follow(turn, now, c, flow, extra)
		}()
		beside := func() { g.leaveFor(turn, "") }
		// Before every other job, because those of a new project without a test wait for this one.
		ready := make(chan struct{})
		var failed any
		go func() {
			defer close(ready)
			defer func() { failed = recover() }()
			// Also before the first job, so that it happens once and in quiet.
			if err := r.History(turn); err != nil && turn.Err() == nil {
				fmt.Fprintln(os.Stderr, "the scan of the history:", err)
			}
			if err := r.Baseline(turn, func() (func(), bool) { return beside, g.enter(turn) }); err != nil && turn.Err() == nil {
				fmt.Fprintln(os.Stderr, "the baseline test:", err)
			}
		}()
		await(ctx, ready, true, longestQuiet(c), moves(log, who))
		if failed != nil {
			panic(failed)
		}
		mend := func() { // open requests first, because they are nearly done
			if err := r.Mend(turn, func() (func(), bool) { return beside, g.enter(turn) }); err != nil && turn.Err() == nil {
				fmt.Fprintln(os.Stderr, "merge conflicts:", err)
			}
		}
		// Beside the tickets, because a conflict can take as long as a ticket, and a round can take hours.
		worked, mended := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(mended)
			mend()
			if err := r.Bots(turn, func() (func(), bool) { return beside, g.enter(turn) }); err != nil && turn.Err() == nil {
				fmt.Fprintln(os.Stderr, "requests of bots:", err)
			}
			for {
				select {
				case <-worked:
					return
				case <-turn.Done():
					return
				case <-time.After(followEvery):
					mend()
				}
			}
		}()
		code := engine(turn, []string{"--once", "--port", "0", "--log-level", "warn", flow}, os.Stderr, os.Stderr)
		close(worked)
		if s != nil {
			if s.polled(l, 0, nil); !ticked {
				s.noLoop(l)
			}
		}
		moved := moves(log, who)
		await(ctx, mended, ticked, longestQuiet(c), moved)
		last, broke := make(chan struct{}), any(nil)
		go func() {
			defer close(last)
			defer func() { broke = recover() }()
			mend() // another request may have been merged in the meantime
		}()
		await(ctx, last, ticked, longestQuiet(c), moved)
		if broke != nil {
			panic(broke) // turn catches it, but only from here
		}
		end()
		<-over
		<-followed
		count := [2]int{} // all, and the bad ones
		printing.Lock()
		for _, res := range r.Results() {
			b, _ := json.Marshal(res)
			if now.tell(res.Ticket, string(b)) || !watch {
				fmt.Println(string(b))
				mine = append(mine, res.Ticket)
			}
			count[0]++
			if res.Bad() {
				count[1]++
			}
		}
		if s != nil { // only the last turn of a project counts, because it may have many
			l.total, l.bad = l.total+count[0], l.bad+count[1]
		} else {
			total, bad = total+count[0], bad+count[1]
		}
		printing.Unlock()
		if err := g.closed(); err != nil {
			return err
		}
		if stuck {
			return fmt.Errorf("the tracker held tickets back, and no job worked for %s; the next run tries them again", idle)
		}
		if err := r.Blocked(); err != nil && ctx.Err() == nil {
			return fmt.Errorf("a job could not start, and the next run tries again: %w", err)
		}
		if code == 1 {
			return errors.New("the orchestrator could not start")
		}
		return nil
	}
	var problems []error
	for look := true; look; {
		if c.SideBySide() {
			s := newSide(now, c, tested.place(), func() error { return cmp.Or(ordered(), paused()) })
			wrong, stop := s.run(ctx, watch, func(ctx context.Context, l *lane) error { return one(ctx, l.route, s, l) })
			for _, l := range s.lanes {
				total, bad = total+l.total, bad+l.bad
			}
			if problems = wrong; stop != nil && !isPause(stop) {
				return total, stop
			} else if stop != nil {
				return total, errors.Join(append(problems, stop)...)
			}
			look = len(problems) == 0 && !(bad > 0 && failedSince(log, first)) && tested.wait(ctx)
			seen = &sync.Map{}
			continue
		}
		for i := range c.Routes { // a tracker that is down must not stop the other routes
			err := one(ctx, i, nil, nil)
			for errors.Is(err, errSwitched) && ctx.Err() == nil {
				err = one(ctx, i, nil, nil) // the jobs that did not start yet, with the new switches
			}
			if o, d := (*control.Order)(nil), (*control.Drain)(nil); errors.As(err, &o) || errors.As(err, &d) {
				return total, err
			}
			if isPause(err) { // it holds for the other routes too
				return total, errors.Join(append(problems, err)...)
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("route %d: %w", i+1, err))
			}
			if ctx.Err() != nil {
				break
			}
		}
		// While a lesson is tested, the round looks for tickets again instead of ending.
		look = len(problems) == 0 && !(bad > 0 && failedSince(log, first)) && tested.wait(ctx)
		seen = &sync.Map{}
	}
	if len(problems) > 0 {
		return total, errors.Join(problems...)
	}
	if bad > 0 && (!watch || failedSince(log, first)) {
		return total, fmt.Errorf("%d of %d runs did not reach a request", bad, total)
	}
	return total, ctx.Err()
}

// isPause reports whether err is the pause of the breaker, and no order of a person.
func isPause(err error) bool {
	p := (*control.Pause)(nil)
	return errors.As(err, &p)
}

// followEvery is how often a run looks at the open requests while its jobs work.
var followEvery = 5 * time.Minute

// followMerges looks at the open requests now, regularly, and once more when the caller is done. What goes
// wrong is told and never stops a job. With merge it also merges where a project allows it, and asks a
// forge less often, because it is called every minute; the last look is only for a round that did something.
func followMerges(ctx context.Context, e command.Env, merge bool, did func() bool) (done func()) {
	look := func(age time.Duration) {
		if err := afterwards.Look(ctx, e, afterwards.Options{Age: age, Merge: merge}); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "requests:", err)
		}
	}
	if merge {
		look(followEvery)
	} else {
		look(0) // whoever starts a run after a merge wants to see it
	}
	stop, over := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(over)
		tick := time.NewTicker(followEvery)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				look(time.Minute)
			}
		}
	}()
	return func() {
		close(stop)
		<-over
		if !merge || did() {
			look(time.Minute)
		}
	}
}

// clean removes the sandboxes that a killed run left behind, also those of a route that was changed
// since or that has no ticket today. A sandbox that cannot be asked does not stop the run.
func clean(c *config.Config, data string) {
	owners, _ := filepath.Glob(filepath.Join(data, "route-*", "sandbox.owner"))
	for _, f := range owners {
		s, ok, err := ports.One[ports.Sandbox](ports.Env{Config: c, Route: c.Routes[0], Data: filepath.Dir(f)}, "sandbox")
		if x, can := s.(ports.Cleaner); err == nil && ok && can {
			err = x.Clean()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "the sandboxes of an earlier run could not be removed:", err)
			return // the next one would fail for the same reason
		}
	}
}

// scratch gives this run a temporary folder of its own, and removes the one of a run that was killed: it
// holds copies of the repos. The caller holds the lock.
func scratch(data string) (gone func(), err error) {
	file := filepath.Join(data, "scratch")
	if old, err := os.ReadFile(file); err == nil && strings.HasPrefix(filepath.Base(string(old)), "proofmill-run-") {
		os.RemoveAll(string(old))
	}
	dir, remove, err := temporary.Dir("proofmill-run-")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, []byte(dir), 0o600); err != nil {
		return nil, errors.Join(err, remove())
	}
	before := os.Getenv("TMPDIR") // empty means the same as not set
	os.Setenv("TMPDIR", dir)
	return func() {
		os.Setenv("TMPDIR", before)
		remove()
	}, nil
}

// lookEvery is the time between two looks at the tracker, and a free place is filled at the next one. A look
// asks for the list and once more for each running job, so with more jobs it comes less often. Otherwise ten
// jobs use up the 5000 calls that GitHub allows in an hour.
func lookEvery(jobs int) time.Duration {
	return min(max(10*time.Second, time.Duration(min(jobs, 100))*2500*time.Millisecond), time.Minute)
}

// workflow writes the orchestrator's own config for one route and returns its path.
func workflow(c *config.Config, in ports.Intake, dir string) (string, error) {
	return workflowOf(c, in, dir, places(c), places(c))
}

// workflowOf is workflow for a route that has jobs places. looks is how many running jobs all orchestrators
// together ask for in one look, see lookEvery.
func workflowOf(c *config.Config, in ports.Intake, dir string, jobs, looks int) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	front, err := in.Workflow(dir)
	if err != nil {
		return "", err
	}
	if t, ok := front["tracker"].(map[string]any); ok {
		t["handoff_evidence"] = "off" // the request itself is the evidence
	}
	front["workspace"] = map[string]any{"root": filepath.Join(dir, "workspaces")}
	// The orchestrator gets a new database for each run of the factory. The ledger and the audit log
	// remember what counts, and an edited ticket or a new answer must get a new try.
	pass := filepath.Join(dir, "pass")
	if err := errors.Join(os.RemoveAll(pass), os.Mkdir(pass, 0o700)); err != nil {
		return "", err
	}
	front["db_path"] = filepath.Join(pass, "sortie.db")
	front["polling"] = map[string]any{"interval_ms": lookEvery(looks).Milliseconds()}
	front["price_table"] = map[string]any{"fetch": false} // no outside call that nobody configured
	// Without this entry each failed ticket gets a comment about max_sessions below, which is not the
	// reason and which nobody can set in factory.yaml.
	front["notifications"] = []any{map[string]any{"kind": "tracker_comment", "events": []string{}}}
	// Repair rounds are inside one run, so the orchestrator starts a job once for each run of the factory.
	// Without max_sessions it would try for ever to move a ticket that the tracker does not let it move. A job that
	// only found that it waits for another ticket is no try, see orchestrator.Waits.
	front["agent"] = map[string]any{"kind": "proofmill", "max_turns": 1, "max_sessions": 1, "max_retry_backoff_ms": 10_000,
		// A job gives no sign of life while its worker runs, or while it waits for another writer. The
		// sandbox has its own time limit.
		"stall_timeout_ms": 0, "turn_timeout_ms": int((24 * time.Hour).Milliseconds()),
		"max_concurrent_agents": jobs, "max_cost_usd": ceiling(c, "usd_per_run"), "max_daily_cost_usd": ceiling(c, "usd_per_day")}
	// JSON is valid YAML, so nothing in a path can change the structure.
	b, err := json.MarshalIndent(front, "", "  ")
	if err != nil {
		return "", err
	}
	flow := filepath.Join(dir, "WORKFLOW.md")
	return flow, os.WriteFile(flow, []byte("---\n"+string(b)+"\n---\n{{ .issue.title }}\n"), 0o600)
}

func doctor(ctx context.Context, c *config.Config, data string, offline bool) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, port := range config.Ports {
		state := "off"
		if f := c.Feature(port); f.On {
			state = "on, " + strings.Join(f.Names(), ", ")
		} else if config.Built[port] == nil {
			state = "off, not built yet"
		}
		fmt.Printf("%-14s %s\n", port, state)
	}
	fmt.Println(parallelLine(c))
	for i, share := range c.Rollout() {
		fmt.Printf("rollout step %d: %v%%\n", i+1, share)
	}
	for _, line := range breakerLines(c, data) {
		fmt.Println(line)
	}
	if recs, err := audit.Read(audit.File(data)); err == nil { // else the lines of the breaker say it
		for _, b := range results.BrokenBefore(recs, c) {
			fmt.Println("note:", b)
		}
		for _, h := range results.Histories(recs, c) {
			for _, line := range h.Lines() {
				fmt.Println("note:", line)
			}
		}
	}
	for _, line := range withoutPerson(c, data) {
		fmt.Println("note:", line)
	}
	for _, line := range afterwards.DriftLines(c, data) {
		fmt.Println(line)
	}
	for _, line := range chainLines(c) {
		fmt.Println(line)
	}
	for _, line := range migrationLines(ctx, ".", data) {
		fmt.Println(line)
	}
	problems := problems(ctx, c, data, offline)
	login, wrong := web.LoginNote(c, data, offline)
	if login != "" {
		fmt.Println("note:", login)
	}
	if wrong != "" {
		problems = append(problems, wrong)
	}
	if len(c.Problems()) == 0 && c.Feature("model_choice").On {
		for _, x := range ports.Reach(ports.Env{Config: c}) {
			who := "the " + x.Role + " reaches its model"
			if x.Role == config.EveryRole {
				who = "models are reached"
			}
			fmt.Printf("note: %s this way: %s (%s). %s\n", who, x.Way.Title, x.Name, x.Way.About)
			if x.Way.Estimated {
				fmt.Println("note: the dollars of this way are an estimate, not billed. They count for the limits all the same.")
			}
		}
	}
	for _, line := range untested(ctx, c, data, offline) {
		fmt.Println("note:", line)
	}
	for i, r := range c.Routes {
		if len(r.To.Repos) > 1 {
			fmt.Printf("note: route %d has %d repos. The planner reads all of them, and its text stands in the request of each, so everybody who can read one of them must be allowed to read all.\n", i+1, len(r.To.Repos))
		}
	}
	if len(c.Models) > 0 {
		fmt.Println("note: no model server was called. The first job shows whether address, key and model name are right.")
	}
	if set := c.Changed(); len(set) > 0 {
		fmt.Printf("note: these settings come from the panel and win over the config file: %s. To go back, use the setup page or remove %s.\n", strings.Join(set, ", "), config.ChangesFile(data))
	}
	var free []string
	for _, r := range config.Ranges {
		// A limit that is off by default is nothing that somebody gave up.
		if math.IsInf(c.Limit(r.Name), 1) && !math.IsInf((&config.Config{}).Limit(r.Name), 1) {
			free = append(free, r.Text)
		}
	}
	if len(free) > 0 {
		fmt.Printf("note: no limit is set for: %s.\n", strings.Join(free, ", "))
	}
	if math.IsInf(c.Limit("parallel"), 1) && (!c.ScaleParallel() || math.IsInf(affordable(c.Limit("usd_per_day"), c.Limit("usd_per_job")), 1)) {
		cpus, mb := c.Peak()
		fmt.Printf("note: every waiting job starts at once. One job needs up to %v CPUs and %v MB, and this machine or cluster has to carry all of them.\n", cpus, mb)
	}
	for _, p := range problems {
		fmt.Println("PROBLEM:", p)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d problems found", len(problems))
	}
	fmt.Println("no problems found")
	return nil
}

// untested names each pack that finds no test in a new project. That stops no job, so it is no problem.
func untested(ctx context.Context, c *config.Config, data string, offline bool, only ...int) (out []string) {
	recs, _ := audit.Read(audit.File(data)) // without a log every project is new, and stored names one that is broken
	for i, r := range c.Routes {
		if !wanted(only, i) {
			continue
		}
		for _, line := range router.Untested(ctx, ports.Env{Config: c, Route: r}, recs, offline) {
			out = append(out, fmt.Sprintf("Route %d: %s", i+1, line))
		}
	}
	return out
}

// withoutPerson names the classes that no person decides about, for each project. It is no problem, because an admin
// chose it, and nobody should find it out after a merge.
func withoutPerson(c *config.Config, data string) (out []string) {
	recs, err := audit.Read(audit.File(data))
	unread := err != nil && !errors.Is(err, os.ErrNotExist)
	state := autonomy.Replay(recs, false)
	for i, r := range c.Routes {
		var open, back []string
		for _, class := range r.SecondClasses() {
			if b := state.WentBack(c, r, class); b != nil {
				back = append(back, fmt.Sprintf("Route %d: a person decides about %s again, although the settings say second_review: %s. An admin can choose it again with second-again.", i+1, class, b.Why))
			} else {
				open = append(open, class)
			}
		}
		switch names := strings.Join(open, ", "); {
		case names == "":
		case r.MayMerge() != 2:
			out = append(out, fmt.Sprintf("Route %d lets a second review decide about %s, but the project does not merge at once, so a person merges these changes too.", i+1, names))
		default:
			out = append(out, fmt.Sprintf("Route %d: no person decides about %s. Such a change merges when a second review says yes to each of its places.", i+1, names))
		}
		out = append(out, back...)
		if unread && len(open) > 0 {
			out = append(out, fmt.Sprintf("Route %d: the audit log cannot be read, so nobody knows whether a merge gave a class back to a person: %v.", i+1, err))
		}
	}
	return out
}

// light names each project that asks to run without people and does not, with everything that is open.
func light(c *config.Config, data string, only ...int) (out []string) {
	if !c.WantsDark() {
		return nil
	}
	recs, err := audit.Read(audit.File(data))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return []string{fmt.Sprintf("The audit log cannot be read, so no project runs without people: %v.", err)}
	}
	for i := range c.Routes {
		why, open := autonomy.WhyLight(c, i, recs, time.Now())
		if why == "" || !wanted(only, i) {
			continue
		}
		line := fmt.Sprintf("Route %d asks for mode: dark, but a person merges, because %s.", i+1, strings.TrimSuffix(why, "."))
		if len(open) > 0 && !strings.Contains(why, open[0]) {
			line += " Open now: " + strings.Join(open, " ")
		} else if len(open) == 0 {
			line += " Every condition is met now, so an admin can turn it on with dark-on."
		}
		out = append(out, line)
	}
	return out
}

// breakerLines says for each threshold of the breaker whether it would trip now, and tells of a pause. It changes
// nothing in the data folder, and it is no problem when one would.
func breakerLines(c *config.Config, data string) (lines []string) {
	f := c.Feature("breaker")
	recs, err := audit.Read(audit.File(data))
	var all []control.Reading
	if err == nil {
		all, err = control.BreakerOf(f.Settings).Read(recs, time.Now())
	}
	if err != nil {
		lines = append(lines, fmt.Sprintf("breaker: nothing can be counted: %v", err))
	}
	for _, r := range all {
		lines = append(lines, "breaker: "+r.String())
	}
	if !f.On {
		return lines
	}
	if p, err := control.Paused(data); err != nil {
		lines = append(lines, "note: "+err.Error())
	} else if p != nil {
		lines = append(lines, "note: "+p.Error()+".")
	} else {
		lines = append(lines, "note: features.breaker is on, and no pause is stored. The breaker does not stop the factory yet. It pauses new jobs when a run finds a threshold reached.")
	}
	return lines
}

// chainLines shows the models of each role in the order in which failover tries them.
func chainLines(c *config.Config) (out []string) {
	for _, role := range slices.Sorted(maps.Keys(c.Models)) {
		line := "models of the " + role + ": " + c.Models[role].Provider + "/" + strings.Join(c.Chain(role), ", then ")
		if len(c.Further[role]) > 0 && c.Way(role) != "builtin" {
			line += " (only the first counts, because failover needs the provider builtin)"
		}
		out = append(out, line)
	}
	if len(c.Further) > 0 {
		out = append(out, "failover: "+map[bool]string{true: "on", false: "off, so only the first model of each role works"}[c.Failover()])
	}
	return out
}

// stored looks for what would stop a run in the data folder. It changes nothing there.
func stored(c *config.Config, data string) (problems []string) {
	if _, err := layout(data); err != nil {
		problems = append(problems, fmt.Sprintf("No run can start: %v.", err))
	}
	file := filepath.Join(data, "audit.jsonl")
	if _, err := os.Stat(file); os.IsNotExist(err) {
		return problems
	}
	if bad, problem, err := audit.Verify(file, 0, ""); err != nil {
		problems = append(problems, fmt.Sprintf("The audit log cannot be read: %v.", err))
	} else if problem != "" {
		problems = append(problems, fmt.Sprintf("No run can start: record %d of the audit log was %s.", bad, problem))
	} else if g := c.Feature("gates"); g.On && slices.Contains(g.Names(), "builtin") && c.Feature("audit").On {
		// A run compares the policy file with the one in the log, so what it would refuse is a problem now.
		if _, err := policy.Load(c); err == nil { // Problems names a file that cannot be read
			if _, err := policy.Current(c, file, func(string, string, any) error { return nil }); err != nil {
				problems = append(problems, err.Error()+".")
			}
		}
	}
	return problems
}

// others looks at the models besides the writer. A job would find the same problems only after the
// writer was paid.
func others(ctx context.Context, c *config.Config, m ports.Models, s ports.Sandbox, writer ports.Worker) []string {
	var out []string
	for port, role := range map[string]string{"plan": "planner", "review_agent": "reviewer"} {
		f := c.Feature(port)
		if name, ok := f.Settings["model"].(string); ok {
			role = name
		}
		if _, set := c.Models[role]; !set && c.Way(role) == "builtin" || !f.On {
			continue
		}
		w, err := m.Worker(role)
		if err != nil && port == "review_agent" {
			continue // reviewer names it
		}
		if err == nil && (w.Image != writer.Image || c.Way(role) != c.Way("writer")) {
			err = ports.ReadyFor(ctx, s, role, w.Image)
		}
		if err != nil {
			out = append(out, fmt.Sprintf("The %s cannot work: %v", role, err))
		}
	}
	if role := c.SecondReviewer(); c.Models[role].Harness != "" && slices.ContainsFunc(c.Routes, func(r config.Route) bool { return len(r.SecondClasses()) > 0 }) {
		// Without a model secondReviewer names it.
		if w, err := m.Worker(role); err == nil && w.Image != writer.Image {
			if err := ports.ReadyFor(ctx, s, role, w.Image); err != nil {
				out = append(out, fmt.Sprintf("The second review by the %s cannot work: %v", role, err))
			}
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out
}

// problems is everything that would stop a job, except what only a run can show. only names the
// routes to look at, by index; without it these are all. What no route owns always counts.
func problems(ctx context.Context, c *config.Config, data string, offline bool, only ...int) []string {
	out := slices.DeleteFunc(c.Problems(), func(p string) bool {
		var n int
		_, err := fmt.Sscanf(p, "Route %d ", &n)
		return err == nil && !wanted(only, n-1)
	})
	out = append(out, model.Unpriced(c)...)
	for i, r := range c.Routes {
		if !wanted(only, i) {
			continue
		}
		if _, err := packs.Load(c.Dir, r.Pack); err != nil {
			out = append(out, fmt.Sprintf("Route %d has a pack that cannot be used: %v.", i+1, err))
		}
	}
	for _, port := range []string{"intake", "plan", "model_choice"} { // Problems names sandbox and gates
		if !c.Feature(port).On {
			out = append(out, fmt.Sprintf("feature %s is off, and no job runs without it.", port))
		}
	}
	if len(out) > 0 {
		return append(out, stored(c, data)...) // the rest needs a config that is sound
	}
	out = stored(c, data)
	for _, x := range ports.Reach(ports.Env{Config: c}) {
		out = append(append(out, x.Unfit...), x.Missing...)
	}
	out = append(append(append(out, reviewer(c)...), secondReviewer(c)...), light(c, data, only...)...)
	if !offline {
		out = append(out, live(ctx, c, only...)...)
	}
	return out
}

func wanted(only []int, i int) bool { return len(only) == 0 || slices.Contains(only, i) }

// reviewer says why the review of every job would fail. The review itself refuses the same.
func reviewer(c *config.Config) []string {
	f := c.Feature("review_agent")
	if !f.On || !slices.Equal(f.Names(), []string{"builtin"}) || len(c.Routes) == 0 {
		return nil
	}
	role, _ := f.Settings["model"].(string)
	if role == "" {
		role = "reviewer"
	}
	m, ok, err := ports.One[ports.Models](ports.Env{Config: c, Route: c.Routes[0]}, "model_choice")
	if err != nil || !ok {
		return []string{fmt.Sprintf("There is no model choice: %v.", err)}
	}
	w, err := m.Worker(role)
	_, asked := c.Features["review_agent"]
	if _, set := c.Models[role]; err != nil && (asked || set) {
		return []string{fmt.Sprintf("The review has no model: %v.", err)}
	}
	if writer, werr := m.Worker("writer"); err == nil && werr == nil && writer.Model == w.Model {
		return []string{fmt.Sprintf("The reviewer %q uses the same model as the writer: %s.", role, w.Model)}
	}
	return nil
}

// secondReviewer says why no second review can work. Every change that needs one waits for a person then.
func secondReviewer(c *config.Config) []string {
	i := slices.IndexFunc(c.Routes, func(r config.Route) bool { return len(r.SecondClasses()) > 0 })
	if i < 0 {
		return nil
	}
	m, ok, err := ports.One[ports.Models](ports.Env{Config: c, Route: c.Routes[i]}, "model_choice")
	if err != nil || !ok {
		return nil // reviewer and the check of the features say it
	}
	if _, err := m.Worker(c.SecondReviewer()); err != nil {
		return []string{fmt.Sprintf("Route %d lets a second review decide, and that has no model: %v.", i+1, err)}
	}
	return nil
}

func live(ctx context.Context, c *config.Config, only ...int) (out []string) {
	var known []string // a server may repeat what it was sent, and its words stand in the problems
	defer func() {
		for i := range out {
			out[i] = withoutSecrets(out[i], known)
		}
	}()
	if g, ok, err := ports.One[ports.Gates](ports.Env{Config: c}, "gates"); err != nil {
		out = append(out, fmt.Sprintf("Feature gates cannot be used: %v.", err))
	} else if ok {
		if d := g.Authorize(ports.AuthRequest{Actor: "doctor", Role: "viewer", Action: "read"}); !d.Allow {
			out = append(out, fmt.Sprintf("Feature gates does not even allow to read: %s.", d.Reason))
		}
	}
	for i, r := range c.Routes {
		if !wanted(only, i) || !slices.Contains(config.Forges, c.Connections[r.To.Connection].Type) {
			continue // Problems already names the type
		}
		known = append(append(known, sent(c.Tracker(r))...), sent(c.Connections[r.To.Connection])...)
		env := ports.Env{Config: c, Route: r}
		if m, ok, err := ports.One[ports.Models](env, "model_choice"); err != nil {
			out = append(out, fmt.Sprintf("Route %d has no model choice: %v.", i+1, err))
		} else if !ok {
			out = append(out, fmt.Sprintf("Route %d: feature model_choice is off, and no job runs without it.", i+1))
		} else if w, err := m.Worker("writer"); err != nil {
			out = append(out, fmt.Sprintf("Route %d has no writer: %v.", i+1, err))
		} else if s, ok, err := ports.One[ports.Sandbox](env, "sandbox"); err != nil {
			out = append(out, fmt.Sprintf("Route %d has no sandbox: %v.", i+1, err))
		} else if !ok {
			out = append(out, fmt.Sprintf("Route %d: feature sandbox is off, and no job runs without it.", i+1))
		} else if err := ports.ReadyFor(ctx, s, "writer", w.Image); err != nil {
			out = append(out, err.Error())
		} else {
			out = append(out, others(ctx, c, m, s, w)...)
			if err := outgoing.New(env, s).Ready(ctx); err != nil {
				out = append(out, fmt.Sprintf("Route %d can send nothing, because gitleaks has to look at it first: %v", i+1, err))
			}
		}
		if err := inTime(ctx, func() error { return reachTracker(ctx, env) }); err != nil {
			out = append(out, fmt.Sprintf("Route %d cannot read tickets from %s: %v.", i+1, r.From.Connection, err))
		} else if err := closable(ctx, env); err != nil {
			out = append(out, fmt.Sprintf("Route %d cannot close a ticket on %s after the merge: %v. Correct it, or set close_ticket: false.", i+1, r.From.Connection, err))
		}
		f, err := router.Forge(env)
		if err != nil {
			out = append(out, fmt.Sprintf("Connection %s cannot be used: %v.", r.To.Connection, err))
			continue
		}
		memory := c.Feature("memory")
		if repo, _ := memory.Settings["repo"].(string); memory.On && repo != "" {
			if _, err := f.Base(ctx, repo); err != nil {
				out = append(out, fmt.Sprintf("Feature memory cannot use the repo %s on %s: %v.", repo, r.To.Connection, err))
			}
		}
		for _, repo := range r.To.Repos {
			if _, err := f.Base(ctx, repo); err != nil {
				out = append(out, fmt.Sprintf("Route %d cannot write to %s: %v.", i+1, repo, err))
			}
		}
	}
	return out
}

// sent is every form in which a client sends the credential of a connection.
func sent(conn config.Connection) (out []string) {
	token, _ := config.Secret(conn.Token) // without one the client says so itself
	parts := []string{token}
	if _, key, ok := strings.Cut(token, ":"); ok { // Jira Cloud: address:key
		parts = append(parts, key)
	}
	if u, err := url.Parse(conn.URL); err == nil && u.User != nil {
		word, _ := u.User.Password()
		parts = append(parts, word)
	}
	for _, p := range parts {
		if p != "" {
			out = append(out, p, url.QueryEscape(p), url.PathEscape(p), base64.StdEncoding.EncodeToString([]byte(p)))
		}
	}
	return out
}

// withoutSecrets takes known credentials out of a text, also one that was cut in the middle, and
// withholds a text with anything else that looks like a secret.
func withoutSecrets(text string, known []string) string {
	longest := 0
	for _, k := range known {
		longest = max(longest, len(k))
	}
	for n := longest; n > 0; n-- { // the longest first: tokens of one kind begin the same way
		for _, k := range known {
			if n == len(k) || n < len(k) && n >= 8 {
				text = strings.ReplaceAll(text, k[:n], "[token]")
			}
		}
	}
	if kind := patch.FindSecret([]byte(text), nil); kind != "" {
		return "A problem is not shown, because its text contains a " + kind + "."
	}
	return text
}

// inTime stops to wait when ctx ends. An intake prepares its workflow without a context.
func inTime(ctx context.Context, do func() error) error {
	done := make(chan error, 1)
	go func() { done <- do() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// closable asks whether the tracker can set the status for finished tickets.
func closable(ctx context.Context, env ports.Env) error {
	if !env.Route.Closes() {
		return nil
	}
	in, _, err := ports.One[ports.Intake](env, "intake")
	if c, ok := in.(ports.Closer); err == nil && ok {
		return c.Closable(ctx)
	}
	return err
}

// reachTracker asks the tracker once for its tickets, in the way the orchestrator does.
func reachTracker(ctx context.Context, env ports.Env) error {
	conn := env.Config.Tracker(env.Route)
	if !slices.Contains(config.Trackers, conn.Type) {
		return nil // Problems already names it
	}
	dir, remove, err := temporary.Dir("proofmill-doctor-")
	if err != nil {
		return err
	}
	defer remove()
	env.Data = dir
	var refused []error // a run leaves these tickets out and goes on
	env.Record = func(action, file string, detail any) error {
		if action == "ticket.refused" {
			why, _ := detail.(map[string]string)
			refused = append(refused, fmt.Errorf("ticket file %s is refused: %s", file, why["reason"]))
		}
		return nil
	}
	in, ok, err := ports.One[ports.Intake](env, "intake")
	if err != nil || !ok {
		return err
	}
	if conn.Type == "file" {
		folder := conn.Path
		if !filepath.IsAbs(folder) {
			folder = filepath.Join(env.Config.Dir, folder)
		}
		if _, err := os.Stat(folder); err != nil { // a run takes it for a folder without tickets
			return err
		}
	}
	if len(refused) > 0 {
		return errors.Join(refused...)
	}
	flow, err := in.Workflow(dir)
	if err != nil {
		return err
	}
	t, err := intake.Adapter(flow)
	if err != nil {
		return err
	}
	_, err = t.FetchCandidateIssues(ctx)
	return err
}
