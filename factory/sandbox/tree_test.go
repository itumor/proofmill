package sandbox

import (
	"archive/tar"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strconv"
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
		"twice":              {reg("x"), reg("x")},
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

// The size in a header is what the reader hands out, also for a file with holes that needs no room in
// the archive. So the header has to be refused, before anything is written.
func TestUnpackLimitsTheSize(t *testing.T) {
	for name, sizes := range map[string][]int64{"one": {maxBytes + 1}, "together": {1, maxBytes}, "so large that the sum is negative": {1, math.MaxInt64}} {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		for i, n := range sizes {
			if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: strconv.Itoa(i), Size: n}); err != nil {
				t.Fatal(err)
			}
			if n == 1 {
				w.Write([]byte("x"))
			}
		}
		if err := unpack(&b, t.TempDir()); err == nil || !strings.Contains(err.Error(), "too much data") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
