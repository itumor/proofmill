package checks

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// benchUnits are the units that count, in the order of Bench.Values.
var benchUnits = [3]string{"ns/op", "B/op", "allocs/op"}

// Bench is one benchmark of a saved `go test -bench -benchmem` output.
type Bench struct {
	Name   string     // with the package before it, when the output names one
	Values [3]float64 // ns/op, B/op and allocs/op; the median when the benchmark ran more than once
}

// benchStart is the name that go test writes before it runs a benchmark. What the benchmark prints itself can stand
// before the name, and between the name and the result.
var benchStart = regexp.MustCompile(`(Benchmark\S*) *\t`)

// ParseBench reads the output of `go test -bench -benchmem`, in the order of its first lines for each benchmark.
// A result that it cannot read is an error, because a benchmark that is left out would look like a good one.
func ParseBench(text string) ([]Bench, error) {
	var names []string
	runs := map[string][][3]float64{}
	pkg := ""
	open, openLine := "", 0 // the benchmark that has a name and no result yet
	unfinished := func() error {
		return fmt.Errorf("line %d, %q: the benchmark has no result", openLine, open)
	}
	n := 0
	for line := range strings.Lines(text) {
		n++
		f := strings.Fields(line)
		if open == "" && len(f) == 2 && f[0] == "pkg:" {
			pkg = f[1] + "."
			continue
		}
		if _, failed, ok := strings.Cut(line, "--- FAIL: Benchmark"); ok {
			return nil, fmt.Errorf("line %d, %q: the benchmark failed", n, "Benchmark"+strings.TrimSpace(failed))
		}
		var result []string
		if at := benchStart.FindStringSubmatchIndex(line); at != nil && isBenchName(line[at[2]:at[3]]) {
			if open != "" {
				return nil, unfinished()
			}
			open, openLine = line[at[2]:at[3]], n
			result = benchResult(strings.Fields(line[at[1]:]))
		} else if open == "" && len(f) > 1 && isBenchName(f[0]) && isCount(f[1]) { // the tabs became spaces
			open, openLine = f[0], n
			result = f[2:]
		} else {
			result = benchResult(f)
		}
		if result == nil {
			continue // a line of a log, or the result comes later
		}
		if open == "" {
			return nil, fmt.Errorf("line %d: a result without the name of its benchmark", n)
		}
		v, err := benchValues(result)
		if err != nil {
			return nil, fmt.Errorf("line %d, %q: %w", n, open, err)
		}
		name := pkg + open
		open = ""
		if _, ok := runs[name]; !ok {
			names = append(names, name)
		}
		runs[name] = append(runs[name], v)
	}
	if open != "" {
		return nil, unfinished()
	}
	if len(names) == 0 {
		return nil, errors.New("there is no benchmark result in it")
	}
	out := make([]Bench, len(names))
	for i, name := range names {
		out[i].Name = name
		for u := range benchUnits {
			var all []float64
			for _, v := range runs[name] {
				all = append(all, v[u])
			}
			out[i].Values[u] = median(all)
		}
	}
	return out, nil
}

// isBenchName follows the rule of go test: no small letter behind "Benchmark".
func isBenchName(s string) bool {
	rest, ok := strings.CutPrefix(s, "Benchmark")
	first, _ := utf8.DecodeRuneInString(rest)
	return ok && !unicode.IsLower(first)
}

func isCount(s string) bool {
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// benchResult gives what stands behind the count of runs, or nil when the line has no result. Printed text can
// touch the count, so only its last digit is sure.
func benchResult(f []string) []string {
	for i := 2; i < len(f); i++ {
		if f[i] == "ns/op" && isCount(f[i-2][len(f[i-2])-1:]) {
			return f[i-1:]
		}
	}
	return nil
}

// benchValues reads the pairs of a number and a unit behind the count of runs. Other units are ignored.
func benchValues(f []string) (v [3]float64, err error) {
	if len(f)%2 != 0 {
		return v, errors.New("the result is not complete")
	}
	var found [3]bool
	for i := 0; i < len(f); i += 2 {
		u := slices.Index(benchUnits[:], f[i+1])
		if u < 0 {
			continue
		}
		x, err := strconv.ParseFloat(f[i], 64)
		if err != nil || math.IsNaN(x) || math.IsInf(x, 0) || x < 0 {
			return v, fmt.Errorf("%q is no number for %s", f[i], f[i+1])
		}
		v[u], found[u] = x, true
	}
	if !found[0] {
		return v, errors.New("the result has no ns/op")
	}
	if !found[1] || !found[2] {
		return v, errors.New("the result has no B/op and allocs/op, so run go test with -benchmem")
	}
	return v, nil
}

func median(all []float64) float64 {
	slices.Sort(all)
	mid := len(all) / 2
	if len(all)%2 == 1 {
		return all[mid]
	}
	return all[mid-1]/2 + all[mid]/2
}

// CompareBench gives one line for each benchmark, and the number of those that grew by more than threshold
// percent in one of their values. Growth from 0 is above every threshold.
func CompareBench(before, after []Bench, threshold float64) (lines []string, worse int, err error) {
	if math.IsNaN(threshold) || math.IsInf(threshold, 0) || threshold < 0 {
		return nil, 0, fmt.Errorf("the threshold must be a finite percentage from 0 up, not %v", threshold)
	}
	news := map[string]Bench{}
	for _, b := range after {
		news[b.Name] = b
	}
	olds := map[string]bool{}
	common := false
	for _, old := range before {
		olds[old.Name] = true
		b, ok := news[old.Name]
		if !ok {
			lines = append(lines, clean(old.Name)+"  not compared: only in the first file")
			continue
		}
		common = true
		line := clean(old.Name)
		var grown []string
		for u, unit := range benchUnits {
			x, y := old.Values[u], b.Values[u]
			line += fmt.Sprintf("  %s %s -> %s", unit, plain(x), plain(y))
			if y > x && (x == 0 || (y-x)*100 > threshold*x) {
				grown = append(grown, unit)
			}
		}
		if len(grown) > 0 {
			worse++
			line += "  worse: " + strings.Join(grown, ", ")
		}
		lines = append(lines, line)
	}
	if !common {
		return nil, 0, errors.New("the two files have no benchmark in common; the package and the number behind the name, such as -8, have to be the same")
	}
	for _, b := range after {
		if !olds[b.Name] {
			lines = append(lines, clean(b.Name)+"  not compared: only in the second file")
		}
	}
	return lines, worse, nil
}

// plain writes a number without an exponent, and without the noise that a median adds behind 15 digits.
func plain(x float64) string {
	if r, err := strconv.ParseFloat(strconv.FormatFloat(x, 'g', 15, 64), 64); err == nil {
		x = r
	}
	return strconv.FormatFloat(x, 'f', -1, 64)
}
