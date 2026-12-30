package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// benchCommand runs the command in an empty folder, so without a factory.yaml, and gives its exit code, its
// output and its errors. The words that end with .txt name recorded files.
func benchCommand(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	recorded, err := filepath.Abs(filepath.Join("testdata", "bench"))
	if err != nil {
		t.Fatal(err)
	}
	args = append([]string(nil), args...)
	for i, a := range args {
		if strings.HasSuffix(a, ".txt") {
			args[i] = filepath.Join(recorded, a)
		}
	}
	t.Chdir(t.TempDir())
	logs := t.TempDir()
	read := func(name string, stream **os.File) func() string {
		f, err := os.Create(filepath.Join(logs, name))
		if err != nil {
			t.Fatal(err)
		}
		was := *stream
		*stream = f
		return func() string {
			*stream = was
			f.Close()
			b, err := os.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	out, errs := read("out", &os.Stdout), read("err", &os.Stderr)
	code = Main(t.Context(), args, nil)
	stdout, stderr = out(), errs()
	if list, err := os.ReadDir("."); err != nil || len(list) != 0 {
		t.Errorf("the command wrote a file: %v %v", list, err)
	}
	return code, stdout, stderr
}

func TestBenchCompare(t *testing.T) {
	const (
		join = "example.com/shop.BenchmarkJoin/small-2  ns/op 328.2 -> "
		sum  = "example.com/shop.BenchmarkSum-2  ns/op 380.9 -> "
		old  = "example.com/shop.BenchmarkOld-2  ns/op 82.19 -> "
	)
	for _, c := range []struct {
		name, before, after string
		code                int
		want                []string
	}{
		{"nothing above the threshold", "before.txt", "same.txt", 0, []string{
			join + "404.2  B/op 208 -> 208  allocs/op 1 -> 1",
			sum + "575.1  B/op 0 -> 0  allocs/op 0 -> 0",
			old + "132.5  B/op 112 -> 112  allocs/op 1 -> 1",
		}},
		{"one is slower", "before.txt", "slower.txt", 1, []string{
			join + "3325  B/op 208 -> 2352  allocs/op 1 -> 49  worse: ns/op, B/op, allocs/op",
			sum + "463.3  B/op 0 -> 0  allocs/op 0 -> 0",
			old + "126.7  B/op 112 -> 112  allocs/op 1 -> 1",
		}},
		{"one is gone", "before.txt", "one-gone.txt", 0, []string{
			join + "404  B/op 208 -> 208  allocs/op 1 -> 1",
			sum + "650  B/op 0 -> 0  allocs/op 0 -> 0",
			"example.com/shop.BenchmarkOld-2  not compared: only in the first file",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errs := benchCommand(t, "bench", "compare", "--threshold", "100", c.before, c.after)
			if want := strings.Join(c.want, "\n") + "\n"; code != c.code || out != want {
				t.Errorf("exit code %d %s\n%s\nwant\n%s", code, errs, out, want)
			}
		})
	}
}

func TestBenchCompareFlagsStandAnywhere(t *testing.T) {
	for _, args := range [][]string{
		{"--threshold", "100", "bench", "compare", "before.txt", "slower.txt"},
		{"bench", "--threshold", "100", "compare", "before.txt", "slower.txt"},
		{"bench", "compare", "before.txt", "--threshold=100", "slower.txt"},
		{"bench", "compare", "before.txt", "slower.txt", "--threshold", "100"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if code, out, errs := benchCommand(t, args...); code != 1 || strings.Count(out, "worse") != 1 {
				t.Errorf("exit code %d %s\n%s", code, errs, out)
			}
		})
	}
}

func TestBenchCompareRefuses(t *testing.T) {
	compare := []string{"bench", "compare", "before.txt", "same.txt"}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no threshold":       {compare, "threshold"},
		"a negative one":     {append(compare[:4:4], "--threshold", "-1"), "threshold"},
		"one that is NaN":    {append(compare[:4:4], "--threshold", "NaN"), "threshold"},
		"an infinite one":    {append(compare[:4:4], "--threshold", "Inf"), "threshold"},
		"one with a word":    {append(compare[:4:4], "--threshold", "ten"), "threshold"},
		"one file":           {append(compare[:3:3], "--threshold", "10"), "two files"},
		"three files":        {append(compare[:4:4], "same.txt", "--threshold", "10"), "two files"},
		"a missing file":     {append(compare[:3:3], "none.txt", "--threshold", "10"), "none.txt"},
		"an unknown command": {[]string{"bench", "run"}, `unknown command "bench run"`},
		"no subcommand":      {[]string{"bench"}, `unknown command "bench"`},
	} {
		t.Run(name, func(t *testing.T) {
			if code, out, errs := benchCommand(t, c.args...); code != 1 || out != "" || !strings.Contains(errs, c.want) {
				t.Errorf("exit code %d\n%s\n%s", code, out, errs)
			}
		})
	}
}
