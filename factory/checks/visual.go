package checks

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"slices"

	"github.com/itumor/proofmill/factory/command"
)

const (
	// mostPixels is the largest picture that is decoded. Two of them take up to 800 MB at 16 bits a channel.
	mostPixels = 50_000_000
	// mostSide keeps a very thin picture from having nearly as many squares as pixels.
	mostSide = 100_000
	// visualCell is the side of the squares in which changed pixels are joined to blocks.
	visualCell = 16
	// visualShare is the threshold without a flag, in percent of the picture. On a page of the panel at 1440x900,
	// a clock that also moved its neighbors changed 0.2, and a form squeezed to one letter a line changed 12.
	visualShare = 1
)

func init() {
	command.All["visual"] = command.Command{NoConfig: true, Help: "diff [--threshold PERCENT] <before.png> <after.png>: print the blocks that differ between two screenshots; fails above the threshold, writes no file",
		Run: func(_ context.Context, _ command.Env, args []string) error { return visual(os.Stdout, args) }}
}

func visual(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("visual diff", flag.ContinueOnError)
	most := fs.Float64("threshold", visualShare, "the share of changed pixels, in percent, above which the command fails")
	var words []string
	for len(args) > 0 { // flags may stand before, between and behind the files
		if err := fs.Parse(args); err != nil {
			return err
		}
		if args = fs.Args(); len(args) > 0 {
			words, args = append(words, args[0]), args[1:]
		}
	}
	if len(words) != 3 || words[0] != "diff" {
		return errors.New("usage: visual diff [--threshold PERCENT] <before.png> <after.png>")
	}
	if !(*most >= 0 && *most <= 100) { // also not a number
		return fmt.Errorf("--threshold must be from 0 to 100, not %v", *most)
	}
	before, after, err := pictures(words[1], words[2])
	if err != nil {
		return err
	}
	blocks, changed := differ(before, after)
	for _, b := range blocks[:min(len(blocks), mostListed)] {
		fmt.Fprintf(w, "block at x=%d y=%d, size %dx%d: %d pixels changed\n", b.Min.X, b.Min.Y, b.Dx(), b.Dy(), b.changed)
	}
	if n := len(blocks) - mostListed; n > 0 {
		fmt.Fprintf(w, "and %d more blocks\n", n)
	}
	all := before.Bounds().Dx() * before.Bounds().Dy()
	share := 100 * float64(changed) / float64(all)
	fmt.Fprintf(w, "%d of %d pixels changed, %s%%\n", changed, all, plain(share))
	if share > *most {
		return fmt.Errorf("the change is above the threshold of %s%%", plain(*most))
	}
	return nil
}

// pictures reads two PNG files of the same size. Both sizes are known before either one is decoded, because a
// small file can hold a picture that fills the memory.
func pictures(before, after string) (a, b image.RGBA64Image, err error) {
	var files [2]*os.File
	var sizes [2]image.Config
	for i, name := range []string{before, after} {
		f, err := os.Open(name)
		if err != nil {
			return nil, nil, err
		}
		defer f.Close()
		c, err := png.DecodeConfig(f)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		if max(c.Width, c.Height) > mostSide || int64(c.Width)*int64(c.Height) > mostPixels {
			return nil, nil, fmt.Errorf("%s is %dx%d, which is too large: at most %d pixels are read, and %d on a side", name, c.Width, c.Height, mostPixels, mostSide)
		}
		files[i], sizes[i] = f, c
	}
	if sizes[0].Width != sizes[1].Width || sizes[0].Height != sizes[1].Height {
		return nil, nil, fmt.Errorf("the sizes differ, so nothing was compared: %s is %dx%d, %s is %dx%d",
			before, sizes[0].Width, sizes[0].Height, after, sizes[1].Width, sizes[1].Height)
	}
	var out [2]image.RGBA64Image
	for i, f := range files {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, nil, err
		}
		p, err := png.Decode(f)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f.Name(), err)
		}
		var ok bool
		if out[i], ok = p.(image.RGBA64Image); !ok { // every kind that png returns can do it
			return nil, nil, fmt.Errorf("%s: pixels of the kind %T are not read", f.Name(), p)
		}
	}
	return out[0], out[1], nil
}

// block is the smallest rectangle around changed pixels that are near each other.
type block struct {
	image.Rectangle
	changed int
}

// differ compares two pictures of the same size pixel by pixel, and returns the blocks, the one with the most
// changed pixels first, and the number of all changed pixels. The colors are compared after the alpha channel
// is multiplied in, so the hidden color of a pixel that is fully transparent does not count.
func differ(a, b image.RGBA64Image) (blocks []block, changed int) {
	cells := map[image.Point]block{}
	r := a.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if a.RGBA64At(x, y) != b.RGBA64At(x, y) {
				at := image.Pt(x/visualCell, y/visualCell)
				c := cells[at]
				cells[at] = block{c.Union(image.Rect(x, y, x+1, y+1)), c.changed + 1}
				changed++
			}
		}
	}
	for at := range cells {
		var one block
		for next := []image.Point{at}; len(next) > 0; {
			at, next = next[len(next)-1], next[:len(next)-1]
			c, ok := cells[at]
			if !ok {
				continue
			}
			delete(cells, at)
			one = block{one.Union(c.Rectangle), one.changed + c.changed}
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					next = append(next, at.Add(image.Pt(dx, dy)))
				}
			}
		}
		blocks = append(blocks, one)
	}
	slices.SortFunc(blocks, func(a, b block) int {
		return cmp.Or(b.changed-a.changed, a.Min.Y-b.Min.Y, a.Min.X-b.Min.X)
	})
	return blocks, changed
}
