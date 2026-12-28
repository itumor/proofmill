package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// format is the layout of the data folder. Raise it with every change that makes the release before
// it misread the folder, and write into docs/factory/guides/upgrade.md what changed.
//
//	1: folders route-1, route-2 and so on
//	2: the folder of a route is named after what the route connects, and requests.json is one for all
const format = 2

// upgrade stores a copy of the data folder before a release with another layout uses it, and stops a
// release that is too old for the folder. The caller holds the lock.
func upgrade(data string) error {
	file := filepath.Join(data, "format")
	have := 1
	raw, err := os.ReadFile(file)
	switch {
	case err == nil:
		if have, err = strconv.Atoi(strings.TrimSpace(string(raw))); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	default:
		routes, err := filepath.Glob(filepath.Join(data, "route-*"))
		if err != nil {
			return err
		}
		if len(routes) == 0 {
			have = format // a new folder
		}
	}
	if have > format {
		return fmt.Errorf("a newer release wrote the data folder %s (layout %d, this release knows %d): use that release, or go back with the copy backup-%d as the upgrade guide says", data, have, format, format)
	}
	if have < format {
		if err := backup(data, fmt.Sprintf("backup-%d", have)); err != nil {
			return fmt.Errorf("nothing was changed, because the data folder could not be copied: %w", err)
		}
	}
	return os.WriteFile(file, []byte(strconv.Itoa(format)+"\n"), 0o600)
}

func backup(data, name string) error {
	to, part := filepath.Join(data, name), filepath.Join(data, name+".part")
	// From an upgrade that stopped right after the copy, or from before somebody went back and worked
	// on with the old release. It stays, under another name, because only a person may throw it away.
	if old, err := os.Stat(to); err == nil {
		if err := os.Rename(to, fmt.Sprintf("%s-until-%d", to, old.ModTime().UnixNano())); err != nil {
			return err
		}
	}
	if err := errors.Join(os.RemoveAll(part), os.Mkdir(part, 0o700)); err != nil {
		return err
	}
	list, err := os.ReadDir(data)
	if err != nil {
		return err
	}
	for _, e := range list {
		from := filepath.Join(data, e.Name())
		switch {
		case strings.HasPrefix(e.Name(), "backup-") || e.Name() == "run.lock":
		case e.IsDir():
			err = os.CopyFS(filepath.Join(part, e.Name()), os.DirFS(from))
		case e.Type().IsRegular():
			var b []byte
			if b, err = os.ReadFile(from); err == nil {
				err = os.WriteFile(filepath.Join(part, e.Name()), b, 0o600)
			}
		}
		if err != nil {
			return err
		}
	}
	return os.Rename(part, to)
}
