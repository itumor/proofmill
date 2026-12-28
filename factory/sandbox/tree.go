package sandbox

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxFiles = 200_000
	maxBytes = 1 << 30
	maxPath  = 1024
	maxDepth = 100
)

func isGit(name string) bool {
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}
	return false
}

// pack writes the files below dir into tw under prefix. Git data stays out.
func pack(tw *tar.Writer, dir, prefix string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isGit(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		// The worker must be able to change its copy, and no name from this machine goes in.
		h.Name, h.Uid, h.Gid, h.Uname, h.Gname = path.Join(prefix, rel), 0, 0, "", ""
		h.Mode |= 0o600
		if d.IsDir() {
			h.Name += "/"
			h.Mode |= 0o700
		}
		if err := tw.WriteHeader(h); err != nil || !info.Mode().IsRegular() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
}

// unpack writes an archive from an untrusted worker below dir. os.Root keeps every path,
// also through symbolic links, inside dir.
func unpack(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(r)
	var total int64
	last := "." // the folder of the entry before, which is checked
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("worker returned a broken archive: %w", err)
		}
		name := path.Clean(h.Name)
		if name == "." || isGit(name) {
			continue
		}
		if n > maxFiles || h.Size > maxBytes-total { // a sum could overflow
			return errors.New("worker returned too much data")
		}
		total += h.Size
		if len(name) > maxPath || strings.Count(name, "/") >= maxDepth {
			return errors.New("worker returned a path that is too long")
		}
		if parent := path.Dir(name); parent != last {
			made, err := folder(root, parent)
			if err != nil {
				return err
			}
			n += made
			last = parent
		}
		switch h.Typeflag {
		case tar.TypeDir:
			_, err = folder(root, name)
		case tar.TypeReg:
			err = writeFile(root, name, h.FileInfo().Mode().Perm()&0o111|0o644, tr)
		case tar.TypeSymlink:
			err = root.Symlink(h.Linkname, name)
		case tar.TypeLink:
			err = root.Link(path.Clean(h.Linkname), name)
		default:
			err = fmt.Errorf("worker returned a special file: %q", name)
		}
		if err != nil {
			return err
		}
	}
}

// folder makes a folder and reports how many levels were new. It does not follow a symbolic link, or
// a link to .git would hide what is written there.
func folder(root *os.Root, name string) (made int, err error) {
	for i := 0; i <= len(name); i++ {
		if i < len(name) && name[i] != '/' {
			continue
		}
		st, err := root.Lstat(name[:i])
		switch {
		case errors.Is(err, fs.ErrNotExist):
			made++
			if err := root.Mkdir(name[:i], 0o755); err != nil {
				return made, err
			}
		case err != nil:
			return made, err
		case !st.IsDir():
			return made, fmt.Errorf("worker returned a file below %q, which is not a folder", name[:i])
		}
	}
	return made, nil
}

func writeFile(root *os.Root, name string, mode fs.FileMode, r io.Reader) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
