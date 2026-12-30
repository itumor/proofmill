// Package fulldisk lets a test see what a program does when the disk is full.
package fulldisk

import (
	"math"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Alone runs the test again in a process of its own, and is true there. go test writes a list of the files that a
// test opens, and that list must not hit the limit of During.
func Alone(t *testing.T) bool {
	t.Helper()
	const mark = "PROOFMILL_TEST_FULL_DISK"
	if os.Getenv(mark) != "" {
		return true
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.count=1", "-test.run=^"+strings.ReplaceAll(t.Name(), "/", "$/^")+"$")
	cmd.Env = append(os.Environ(), mark+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(out), "no tests to run") {
		t.Errorf("%v\n%s", err, out)
	}
	return false
}

// During runs do while no file of this process can grow beyond size bytes. A write gets as far as it can and
// then fails, as on a full disk; making and renaming files still works, as it often does there. The limit counts
// for the whole process and for what it starts, so no other test may run at the same time.
func During(t testing.TB, size int64, do func()) {
	t.Helper()
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	full := old
	full.Cur = min(uint64(size), math.MaxInt64)
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &full); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &old); err != nil {
			t.Fatal(err)
		}
	}()
	do()
}
