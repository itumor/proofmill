package audit

import (
	"os"

	"golang.org/x/sys/windows"
)

// lock waits until no other process writes to f. Closing f gives the lock back. The locked byte
// is far behind the end of the file, because Windows also stops readers of a locked range.
func lock(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{OffsetHigh: 1 << 30})
}
