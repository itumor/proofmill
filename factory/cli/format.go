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

// layout says which layout the data folder has. It fails when a newer release wrote it.
func layout(data string) (int, error) {
	file := filepath.Join(data, "format")
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		routes, err := filepath.Glob(filepath.Join(data, "route-*"))
		if len(routes) == 0 {
			return format, err // a new folder
		}
		return 1, err
	} else if err != nil {
		return 0, err
	}
	have, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", file, err)
	}
	if have > format {
		return 0, fmt.Errorf("a newer release wrote the data folder %s (layout %d, this release knows %d): use that release, or go back with the copy backup-%d as the upgrade guide says", data, have, format, format)
	}
	return have, nil
}

// upgrade stores a copy of the data folder before a release with another layout uses it, and stops a
// release that is too old for the folder. The caller holds the lock.
func upgrade(data string) error {
	have, err := layout(data)
	if err != nil {
		return err
	}
	if have < format {
		if err := backup(data, fmt.Sprintf("backup-%d", have)); err != nil {
			return fmt.Errorf("nothing was changed, because the data folder could not be copied: %w", err)
		}
	}
	file, text := filepath.Join(data, "format"), strconv.Itoa(format)+"\n"
	if raw, err := os.ReadFile(file); err == nil && string(raw) == text {
		return nil
	}
	// In one step, because no release starts with half a file.
	if err := os.WriteFile(file+".new", []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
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
	defer os.RemoveAll(part) // when it fails: on a full disk no release could work next to half a copy
	list, err := os.ReadDir(data)
	if err != nil {
		return err
	}
	for _, e := range list {
		from := filepath.Join(data, e.Name())
		switch {
		case strings.HasPrefix(e.Name(), "backup-") || e.Name() == "run.lock" || e.Name() == "scratch":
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
