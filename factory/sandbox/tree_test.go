package sandbox

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(t *testing.T, hs ...tar.Header) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range hs {
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		h.Mode = 0o4777
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			w.Write([]byte("x"))
		}
	}
	w.Close()
	return &b
}

func TestUnpackStaysInside(t *testing.T) {
	outside := t.TempDir()
	reg := func(n string) tar.Header { return tar.Header{Typeflag: tar.TypeReg, Name: n} }
	for name, hs := range map[string][]tar.Header{
		"parent":             {reg("../evil")},
		"through symlink":    {{Typeflag: tar.TypeSymlink, Name: "l", Linkname: outside}, reg("l/evil")},
		"device":             {{Typeflag: tar.TypeChar, Name: "d"}},
		"git through a link": {{Typeflag: tar.TypeSymlink, Name: "g", Linkname: ".git"}, {Typeflag: tar.TypeDir, Name: "g/hooks"}, reg("g/hooks/x")},
		"link to a folder":   {{Typeflag: tar.TypeDir, Name: "d"}, {Typeflag: tar.TypeSymlink, Name: "l", Linkname: "d"}, reg("l/x")},
		"deep":               {reg(strings.Repeat("d/", 5000) + "x")},
		"long":               {reg(strings.Repeat("d", 2000) + "/x")},
		"hard link outside":  {{Typeflag: tar.TypeLink, Name: "h", Linkname: "../../etc/hosts"}},
	} {
		dir := filepath.Join(t.TempDir(), "in")
		os.Mkdir(dir, 0o700)
		if err := unpack(archive(t, hs...), dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if _, err := os.Stat(filepath.Join(dir, "..", "evil")); err == nil {
			t.Errorf("%s: wrote outside", name)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			t.Errorf("%s: git data came back", name)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) > 0 {
		t.Error("wrote through a symbolic link")
	}
	dir := t.TempDir()
	if err := unpack(archive(t, reg("./a/run.sh"), reg(".git/config"), reg("sub/.GIT/hooks/x")), dir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "a/run.sh")); err != nil || st.Mode() != 0o755 {
		t.Error("control file:", err, st)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Error("git data came back")
	}
}
