// Package scratch makes temporary folders and removes them again. Whoever makes one gets a function that removes
// exactly this folder and takes no path, so no other code has to remove files by a path.
package scratch

import (
	"os"
	"sync"
)

// Dir makes a new folder in the temporary folder of the system. Its name begins with prefix.
func Dir(prefix string) (dir string, remove func() error, err error) { return In("", prefix) }

// In is Dir with another parent. An empty one means the temporary folder of the system.
//
// remove deletes the folder with all that is in it. It removes a symbolic link and never what the link points to.
// Once the folder is gone, a further call does nothing, also when something new has the same path. When it failed,
// the folder is still there, and a further call tries again. When err is not nil, remove does nothing.
func In(parent, prefix string) (dir string, remove func() error, err error) {
	if dir, err = os.MkdirTemp(parent, prefix); err != nil {
		return "", func() error { return nil }, err
	}
	var mu sync.Mutex
	gone := false
	return dir, func() error {
		mu.Lock()
		defer mu.Unlock()
		if gone {
			return nil
		}
		err := os.RemoveAll(dir)
		gone = err == nil
		return err
	}, nil
}
