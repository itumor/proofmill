package scheduler

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTouches(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"r:a.go", "r:a.go", true}, {"r:a.go", "R:a.go", true}, {"r:web/", "r:web/x/y.js", true}, {"r:web/", "r:web/x/", true},
		{"r:*.go", "r:a.go", true}, {"r:web/*", "r:web/", true}, {"r:*", "r:web/", true}, {"r:[", "r:a", true}, {"r:/", "r:/", true},
		{"r:a.go", "r:b.go", false}, {"r:a.go", "s:a.go", false}, {"r:web/", "r:website/", false}, {"r:web/", "r:web.go", false},
		{"r:*.go", "r:a.js", false}, {"r:api/*", "r:web/", false},
		{"r:CHANGELOG.md", "r:CHANGELOG.md", false}, {"r:docs/A.MD", "r:docs/A.MD", false}, {"r:docs/", "r:docs/a.md", true}, {"r:a.mdx", "r:a.mdx", true},
	} {
		if touches(c.a, c.b) != c.want || touches(c.b, c.a) != c.want {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.want)
		}
	}
}

func TestSharedFiles(t *testing.T) {
	l := &Leases{}
	var err error
	if l.shared, err = shared([]any{"factory.schema.json", "api/*.go"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		a, b []string
		want bool
	}{
		{[]string{"r:factory.schema.json", "r:a.go"}, []string{"r:factory.schema.json", "r:b.go"}, false},
		{[]string{"r:factory.schema.json", "r:a.go"}, []string{"r:factory.schema.json", "r:a.go"}, true},
		{[]string{"r:api/x.go"}, []string{"r:api/x.go"}, false},
		{[]string{"r:api/v1/x.go"}, []string{"r:api/v1/x.go"}, true},
		{[]string{"r:api/"}, []string{"r:api/x.go"}, true}, // a whole folder is more than the shared file
		{[]string{"r:api/*.go"}, []string{"r:api/*.go"}, true},
	} {
		if l.overlap(c.a, c.b) != c.want || l.overlap(c.b, c.a) != c.want {
			t.Errorf("%s and %s: want %v", c.a, c.b, c.want)
		}
	}
	for _, bad := range []any{"a.go", []any{1}, []any{""}, []any{"["}} {
		if _, err := shared(bad); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
}

func TestOneWriterPerArea(t *testing.T) {
	l, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(l.dir) // a second router with the same data folder
	if err != nil {
		t.Fatal(err)
	}
	var writers [3]atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			area := rand.IntN(3)
			who := []*Leases{l, other}[i%2]
			release, err := who.Acquire(t.Context(), fmt.Sprint("job-", i), []string{fmt.Sprintf("r:%d/x", area), fmt.Sprintf("s:%d/", area)})
			if err != nil {
				t.Error(err)
				return
			}
			if writers[area].Add(1) != 1 {
				t.Error("two writers in area", area)
			}
			writers[area].Add(-1)
			release()
			release()
		})
	}
	wg.Wait()
	// Control: jobs in different areas hold their leases at the same time.
	for i := range 3 {
		if _, err := l.Acquire(t.Context(), fmt.Sprint(i), []string{fmt.Sprintf("r:%d/", i)}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := other.Acquire(ctx, "late", []string{"r:1/x"}); !errors.Is(err, context.Canceled) {
		t.Error("a held area was given away:", err)
	}
}

// The helper takes a lease in its own process and then waits to be killed.
func TestMain(m *testing.M) {
	if dir := os.Getenv("SCHEDULER_TEST_DIR"); dir != "" {
		l, err := Open(dir)
		if err == nil {
			_, err = l.Acquire(context.Background(), "crashed", []string{"r:web/"})
		}
		fmt.Println("held", err)
		select {}
	}
	os.Exit(m.Run())
}

func TestLeaseSurvivesACrash(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "SCHEDULER_TEST_DIR="+dir)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	if !strings.HasPrefix(line, "held <nil>") {
		t.Fatal(line)
	}
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gone, stop := context.WithCancel(t.Context())
	stop()
	later := time.Now().Add(time.Hour)
	l.now = func() time.Time { return later }
	for _, job := range []string{"crashed", "other"} {
		if _, err := l.Acquire(gone, job, []string{"r:web/x"}); err == nil {
			t.Errorf("%s took the area of a living router", job)
		}
	}
	cmd.Process.Kill()
	cmd.Wait()
	l.now = time.Now
	if _, err := l.Acquire(gone, "other", []string{"r:web/x"}); err == nil {
		t.Error("another job took the area before the restart")
	}
	release, err := l.Acquire(gone, "crashed", []string{"r:web/x"})
	if err != nil {
		t.Fatal("the restarted job does not get its own area:", err)
	}
	release()
	if _, err := l.Acquire(gone, "other", []string{"r:web/x"}); err != nil {
		t.Error("a released area is still held:", err)
	}
}

func TestDeadLeaseExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		l.edit(func([]lease) []lease {
			return []lease{{Job: "gone", Areas: []string{"r:a"}, Owner: "router-dead", Expires: time.Now().Add(ttl)}}
		})
		start := time.Now()
		release, err := l.Acquire(t.Context(), "next", []string{"r:a"})
		if err != nil || time.Since(start) < ttl || time.Since(start) > ttl+time.Second {
			t.Error(err, time.Since(start))
		}
		release()
	})
}

// The disk is full when a job ends, often because of its own files. Its lease ends all the same, or the next job
// for these files would wait for a job that is long over.
func TestALeaseEndsOnAFullDisk(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	release, err := l.Acquire(t.Context(), "A", []string{"r:a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { // nothing new can be written, as on a full disk
		t.Fatal(err)
	}
	release()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !free(l, "B", "r:a.go") || !free(l, "A", "r:a.go") {
		t.Error("the lease of a job that is over still holds its files")
	}
}

// The clock was a day ahead when a router was killed. Its lease lasts no longer than any other one.
func TestADeadLeaseFromTheFutureEnds(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for expires, want := range map[time.Duration]bool{24 * time.Hour: true, ttl / 2: false} {
		if err := l.edit(func([]lease) []lease {
			return []lease{{Job: "A", Areas: []string{"r:a.go"}, Owner: "router-gone", Expires: time.Now().Add(expires)}}
		}); err != nil {
			t.Fatal(err)
		}
		if free(l, "B", "r:a.go") != want {
			t.Errorf("a lease of a dead router that ends in %s: free is %v", expires, !want)
		}
	}
}

// free says whether job gets the area without a wait.
func free(l *Leases, job, area string) bool {
	ctx, stop := context.WithCancel(context.Background())
	stop() // Acquire looks once before it waits
	release, err := l.Acquire(ctx, job, []string{area})
	if err == nil {
		release()
	}
	return err == nil
}
