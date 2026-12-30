package cli

import (
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"strings"
	"testing"
)

// The command works in a folder without a factory.yaml, and its exit code says whether the change is too big.
func TestVisualDiff(t *testing.T) {
	t.Chdir(t.TempDir())
	save := func(name string, height int, filled image.Rectangle) {
		p := image.NewNRGBA(image.Rect(0, 0, 200, height))
		for y := filled.Min.Y; y < filled.Max.Y; y++ {
			for x := filled.Min.X; x < filled.Max.X; x++ {
				p.Set(x, y, color.Black)
			}
		}
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, p); err != nil {
			t.Fatal(err)
		}
	}
	save("before.png", 100, image.Rectangle{})
	save("same.png", 100, image.Rectangle{})
	save("block.png", 100, image.Rect(30, 40, 80, 60))
	save("taller.png", 120, image.Rectangle{})

	for after, want := range map[string]struct {
		code      int
		out, errs string
	}{
		"same.png":   {0, "0 of 20000 pixels changed, 0%\n", ""},
		"block.png":  {1, "block at x=30 y=40, size 50x20: 1000 pixels changed\n1000 of 20000 pixels changed, 5%\n", "above the threshold of 1%"},
		"taller.png": {1, "", "before.png is 200x100, taller.png is 200x120"},
	} {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		readErr, writeErr, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = write, writeErr
		code := Main(t.Context(), []string{"visual", "diff", "before.png", after}, nil)
		os.Stdout, os.Stderr = oldOut, oldErr
		write.Close()
		writeErr.Close()
		out, _ := io.ReadAll(read)
		errs, _ := io.ReadAll(readErr)
		if code != want.code || string(out) != want.out || !strings.Contains(string(errs), want.errs) || want.errs == "" && len(errs) > 0 {
			t.Errorf("%s: exit code %d, printed %q and %q", after, code, out, errs)
		}
	}
}
