// Package fulldisk lets a test see what a program does when the disk is full.
package fulldisk

import (
	"math"
	"testing"

	"golang.org/x/sys/unix"
)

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
