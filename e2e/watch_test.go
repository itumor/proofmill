package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/internal/waittest"
)

// keeping is a factory that runs until the test ends it.
type keeping struct {
	*job
	t    *testing.T
	repo string
	cmd  *exec.Cmd
	out  bytes.Buffer
	over chan error
}

func (k *keeping) start() {
	k.t.Helper()
	k.out.Reset()
	k.cmd, k.over = k.command(context.Background(), "run", "--watch", "--every", "1s"), make(chan error, 1)
	k.cmd.Stdout, k.cmd.Stderr = &k.out, &k.out
	if err := k.cmd.Start(); err != nil {
		k.t.Fatal(err)
	}
	go func() { k.over <- k.cmd.Wait() }()
	k.until("the factory keeps running", func() bool {
		w := control.Watching(k.data())
		return w != nil && w.PID == k.cmd.Process.Pid
	})
}

func (k *keeping) data() string { return filepath.Join(k.dir, "data") }

// until waits as long as a job with its containers may take on a busy machine.
func (k *keeping) until(what string, cond func() bool) {
	k.t.Helper()
	err := waittest.UntilWithin(waittest.Within(k.t, 3*time.Minute, 20*time.Second), 200*time.Millisecond, func() error {
		if !cond() {
			return fmt.Errorf("not yet: %s", what)
		}
		return nil
	})
	if err != nil {
		b, _ := os.ReadFile(audit.File(k.data()))
		k.t.Fatalf("%v\n%s", err, b[max(0, len(b)-3000):])
	}
}

func (k *keeping) requests() int {
	_, pulls := k.s.seen(k.t, k.repo)
	return len(pulls)
}

func (k *keeping) ticket(key string) {
	k.t.Helper()
	file := filepath.Join(k.dir, "tickets", key+".yaml")
	if err := os.WriteFile(file, []byte(strings.Replace(ticket, "T-1", key, 1)), 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// first is the number of the first record of a job with this action, or 0.
func (k *keeping) first(action, job string) int {
	recs, err := audit.Read(audit.File(k.data()))
	if err != nil {
		k.t.Fatal(err)
	}
	for _, r := range recs {
		if r.Action == action && (job == "" || r.Job == job) {
			return r.Seq
		}
	}
	return 0
}

func (k *keeping) level(from, to string) {
	k.t.Helper()
	file := filepath.Join(k.dir, "factory.yaml")
	b, _ := os.ReadFile(file)
	text := strings.Replace(string(b), from, to, 1)
	if text == string(b) {
		k.t.Fatal("factory.yaml has another form now")
	}
	part := filepath.Join(k.dir, "next.yaml")
	os.WriteFile(part, []byte(text), 0o600)
	if err := os.Rename(part, file); err != nil {
		k.t.Fatal(err)
	}
}

func TestWatch(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	bin, s := build(t), start(t)
	repo := "w" + random()[:8]
	s.newRepo(t, repo)
	k := &keeping{job: newJob(t, bin, s, repo, ticket, fix, ""), t: t, repo: repo}
	k.start()
	t.Cleanup(func() { k.cmd.Process.Kill() })
	k.until("a request for the first ticket", func() bool { return k.requests() == 1 })

	k.ticket("T-2")
	k.until("a request for a ticket that came while it runs", func() bool { return k.requests() == 2 })

	// A switch counts without a restart: this one stops at the plan.
	k.level("  - from:", "  - autonomy: observe\n    from:")
	k.ticket("T-3")
	k.until("the plan of the third ticket", func() bool { return k.first("job.planned", "T-3") > 0 })
	if n := k.requests(); n != 2 {
		t.Errorf("%d requests, and a level that only plans opened one", n)
	}
	k.level("  - autonomy: observe\n    from:", "  - from:")
	k.until("a request for the third ticket", func() bool { return k.requests() == 3 })

	if out, err := k.run("stop"); err != nil || !strings.Contains(out, "No job starts and nothing merges") {
		t.Fatal(err, out)
	}
	k.ticket("T-4")
	if out, err := k.run("run"); err == nil || !strings.Contains(out, "stopped by") {
		t.Error("a run started after the stop:", out)
	}
	// The machine goes down without a word, and the service comes back.
	k.cmd.Process.Kill()
	waittest.Receive(t, k.over, "the end of the killed process")
	if control.Watching(k.data()) != nil {
		t.Error("a killed process still counts as running")
	}
	k.start()
	k.until("the factory says that it waits", func() bool { w := control.Watching(k.data()); return w != nil && !w.Working })
	if n := k.first("gate.start", "T-4"); n != 0 {
		t.Error("a job started while the factory was stopped")
	}
	if out, err := k.run("start"); err != nil || !strings.Contains(out, "works again") {
		t.Fatal(err, out)
	}
	k.until("a request for the ticket that waited", func() bool { return k.requests() == 4 })
	if job, start := k.first("gate.start", "T-4"), k.first("factory.started", ""); job < start {
		t.Errorf("the job is record %d and the start is record %d", job, start)
	}

	k.cmd.Process.Signal(syscall.SIGTERM)
	if err := waittest.Receive(t, k.over, "the end of the factory"); err != nil {
		t.Errorf("it ended with %v: %s", err, k.out.String())
	}
	if n := k.requests(); n != 4 {
		t.Errorf("%d requests for 4 tickets", n)
	}
}
