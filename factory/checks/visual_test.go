package checks

import (
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// page is a white picture of 1000x500 with a filled rectangle for each of the others.
func page(filled ...image.Rectangle) *image.NRGBA {
	p := image.NewNRGBA(image.Rect(0, 0, 1000, 500))
	draw.Draw(p, p.Bounds(), image.White, image.Point{}, draw.Src)
	for _, r := range filled {
		draw.Draw(p, r, image.Black, image.Point{}, draw.Src)
	}
	return p
}

func savePNG(t *testing.T, name string, p image.Image) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, p); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestVisualDiff(t *testing.T) {
	clear, hidden, faint := page(), page(), page()
	clear.SetNRGBA(5, 5, color.NRGBA{})
	hidden.SetNRGBA(5, 5, color.NRGBA{R: 255})
	faint.SetNRGBA(5, 5, color.NRGBA{R: 255, A: 128})
	noAlpha := image.NewGray(page().Bounds())
	draw.Draw(noAlpha, noAlpha.Bounds(), image.White, image.Point{}, draw.Src)
	one := image.Rect(100, 60, 300, 100) // 8000 of 500000 pixels, 1.6%

	for name, c := range map[string]struct {
		before, after image.Image
		flags         []string
		out, err      string
	}{
		"same":                   {before: page(one), after: page(one), out: "0 of 500000 pixels changed, 0%\n"},
		"same at zero":           {before: page(), after: page(), flags: []string{"--threshold", "0"}, out: "0 of 500000 pixels changed, 0%\n"},
		"above":                  {before: page(), after: page(one), out: "block at x=100 y=60, size 200x40: 8000 pixels changed\n8000 of 500000 pixels changed, 1.6%\n", err: "above the threshold of 1%"},
		"at the threshold":       {before: page(), after: page(one), flags: []string{"--threshold=1.6"}, out: "block at x=100 y=60, size 200x40: 8000 pixels changed\n8000 of 500000 pixels changed, 1.6%\n"},
		"below":                  {before: page(), after: page(image.Rect(990, 490, 1000, 500)), out: "block at x=990 y=490, size 10x10: 100 pixels changed\n100 of 500000 pixels changed, 0.02%\n"},
		"far apart, big first":   {before: page(), after: page(image.Rect(0, 0, 2, 2), image.Rect(500, 300, 510, 310)), out: "block at x=500 y=300, size 10x10: 100 pixels changed\nblock at x=0 y=0, size 2x2: 4 pixels changed\n104 of 500000 pixels changed, 0.0208%\n"},
		"many small ones add up": {before: page(), after: page(image.Rect(0, 0, 60, 60), image.Rect(500, 300, 560, 360)), out: "block at x=0 y=0, size 60x60: 3600 pixels changed\nblock at x=500 y=300, size 60x60: 3600 pixels changed\n7200 of 500000 pixels changed, 1.44%\n", err: "above the threshold"},
		"hidden color":           {before: clear, after: hidden, flags: []string{"--threshold", "0"}, out: "0 of 500000 pixels changed, 0%\n"},
		"half transparent":       {before: hidden, after: faint, flags: []string{"--threshold", "0"}, out: "block at x=5 y=5, size 1x1: 1 pixels changed\n1 of 500000 pixels changed, 0.0002%\n", err: "above the threshold of 0%"},
		"another kind of pixels": {before: page(), after: noAlpha, out: "0 of 500000 pixels changed, 0%\n"},
		"other size":             {before: page(), after: image.NewNRGBA(image.Rect(0, 0, 1000, 501)), err: "before.png is 1000x500, "},
	} {
		t.Run(name, func(t *testing.T) {
			before, after := savePNG(t, "before.png", c.before), savePNG(t, "after.png", c.after)
			var out strings.Builder
			err := visual(&out, append([]string{"diff", before, after}, c.flags...))
			if out.String() != c.out {
				t.Errorf("printed %q, not %q", out.String(), c.out)
			}
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("error %v, not %q", err, c.err)
			}
			if name == "other size" && !strings.Contains(err.Error(), "after.png is 1000x501") {
				t.Errorf("the second size is missing: %v", err)
			}
			for _, f := range []string{before, after} {
				if all, err := os.ReadDir(filepath.Dir(f)); err != nil || len(all) != 1 {
					t.Errorf("files beside the picture: %v %v", all, err)
				}
			}
		})
	}
}

func TestVisualDiffStopsItsList(t *testing.T) {
	var dots []image.Rectangle
	for i := range mostListed + 3 {
		x, y := i%20*50, i/20*50
		dots = append(dots, image.Rect(x, y, x+1, y+1))
	}
	var out strings.Builder
	if err := visual(&out, []string{"diff", savePNG(t, "before.png", page()), savePNG(t, "after.png", page(dots...))}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "block at") != mostListed || !strings.Contains(out.String(), "\nand 3 more blocks\n53 of 500000") {
		t.Error(out.String())
	}
}

func TestVisualDiffRefuses(t *testing.T) {
	good := savePNG(t, "good.png", page())
	raw, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Only the header says how large it is. The pixels behind it are those of the small picture.
	claim := func(name string, width, height uint32) string {
		p := append([]byte{}, raw...)
		binary.BigEndian.PutUint32(p[16:], width)
		binary.BigEndian.PutUint32(p[20:], height)
		binary.BigEndian.PutUint32(p[29:], crc32.ChecksumIEEE(p[12:29]))
		return write(name, p)
	}
	big, thin, cut, text := claim("huge.png", 20000, 20000), claim("thin.png", 100001, 1), write("cut.png", raw[:len(raw)/2]), write("text.png", []byte("no picture"))

	for want, args := range map[string][]string{
		"huge.png is 20000x20000, which is too large": {"diff", good, big},
		"thin.png is 100001x1, which is too large":    {"diff", thin, good},
		"cut.png: ":              {"diff", good, cut},
		"text.png: ":             {"diff", text, good},
		"missing.png":            {"diff", good, "missing.png"},
		"from 0 to 100, not NaN": {"diff", "--threshold", "NaN", good, good},
		"from 0 to 100, not -1":  {"diff", good, "--threshold=-1", good},
		"from 0 to 100, not 101": {"diff", good, good, "--threshold", "101"},
		"usage: visual diff":     {"diff", good},
		"usage: visual diff [":   {"accept", good, good},
	} {
		var out strings.Builder
		if err := visual(&out, args); err == nil || !strings.Contains(err.Error(), want) || out.Len() > 0 {
			t.Errorf("%v: error %v, not %q, and printed %q", args, err, want, out.String())
		}
	}
}
