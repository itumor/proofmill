package checks

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// Recorded with -v and -count 2, in two packages with a benchmark of the same name.
const recordedBench = `goos: linux
goarch: arm64
pkg: example.com/a
BenchmarkSum
Benchmarking 3 things
BenchmarkSum-2                	 2946750	       380.9 ns/op	21002.09 MB/s	       0 B/op	       0 allocs/op
BenchmarkSum-2                	 3097891	       460.8 ns/op	17360.87 MB/s	       8 B/op	       1 allocs/op
PASS
ok  	example.com/a	1.333s
pkg: example.com/b
BenchmarkSum-2                	  294855	      3932 ns/op	    2352 B/op	      49 allocs/op
BenchmarkJoin/small-2         	  617293	 1234567 ns/op	    2352 B/op	      49 allocs/op
PASS
ok  	example.com/b	1.292s
`

func TestParseBench(t *testing.T) {
	want := []Bench{
		{"example.com/a.BenchmarkSum-2", [3]float64{420.85, 4, 0.5}},
		{"example.com/b.BenchmarkSum-2", [3]float64{3932, 2352, 49}},
		{"example.com/b.BenchmarkJoin/small-2", [3]float64{1234567, 2352, 49}},
	}
	for name, text := range map[string]string{"unix": recordedBench, "windows": strings.ReplaceAll(recordedBench, "\n", "\r\n")} {
		if got, err := ParseBench(text); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

// Recorded from benchmarks that log, print without a new line, and do neither.
const (
	loggedBench = "2026/12/30 01:31:09 hello\n" +
		"goos: linux\ngoarch: arm64\npkg: example.com/log\n" +
		"BenchmarkLog-10      \t2026/12/30 01:31:09 hello\n" +
		"    1000\t        50.67 ns/op\t      15 B/op\t       1 allocs/op\n" +
		"42 thingsBenchmarkPrint-10    \t42 things    1000\t        54.71 ns/op\t      14 B/op\t       1 allocs/op\n" +
		"BenchmarkQuiet-10    \t    1000\t        32.33 ns/op\t      14 B/op\t       1 allocs/op\n" +
		"PASS\nok  \texample.com/log\t0.004s\n"
	loggedBenchVerbose = "goos: linux\ngoarch: arm64\npkg: example.com/log\n" +
		"BenchmarkLog\n2026/12/30 01:31:10 hello\n2026/12/30 01:31:10 hello\n" +
		"BenchmarkLog-10      \t    1000\t        50.67 ns/op\t      15 B/op\t       1 allocs/op\n" +
		"BenchmarkPrint\n" +
		"42 things42 thingsBenchmarkPrint-10    \t    1000\t        54.71 ns/op\t      14 B/op\t       1 allocs/op\n" +
		"BenchmarkQuiet\n" +
		"BenchmarkQuiet-10    \t    1000\t        32.33 ns/op\t      14 B/op\t       1 allocs/op\n" +
		"PASS\nok  \texample.com/log\t0.003s\n"
)

func TestParseBenchThatPrints(t *testing.T) {
	want := []Bench{
		{"example.com/log.BenchmarkLog-10", [3]float64{50.67, 15, 1}},
		{"example.com/log.BenchmarkPrint-10", [3]float64{54.71, 14, 1}},
		{"example.com/log.BenchmarkQuiet-10", [3]float64{32.33, 14, 1}},
	}
	for name, text := range map[string]string{
		"plain":      loggedBench,
		"verbose":    loggedBenchVerbose,
		"windows":    strings.ReplaceAll(loggedBench, "\n", "\r\n"),
		"many lines": strings.ReplaceAll(loggedBench, "\t2026/12/30 01:31:09 hello\n", "\thello\n7 more\npkg: none\nBenchmarkOther 3 times\n\n"),
		"big count":  strings.ReplaceAll(loggedBench, "things    1000", "things12345678"),
	} {
		if got, err := ParseBench(text); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
}

func TestParseBenchTakesTheMedian(t *testing.T) {
	text := ""
	for _, ns := range []string{"900", "100", "110"} {
		text += "BenchmarkX 5 " + ns + " ns/op 0 B/op 0 allocs/op\n"
	}
	if got, err := ParseBench(text); err != nil || len(got) != 1 || got[0].Values[0] != 110 {
		t.Errorf("%v %v", got, err)
	}
}

func TestParseBenchRefuses(t *testing.T) {
	for text, want := range map[string]string{
		"":                                     "no benchmark",
		"PASS\nok example.com/a":               "no benchmark",
		"BenchmarkX\n":                         "no benchmark",
		"BenchmarkX-8 1000 111 ns/op":          "-benchmem",
		"BenchmarkX-8 1000 111 ns/op 5 B/op":   "-benchmem",
		"BenchmarkX-8 1000 5 B/op 1 allocs/op": "no ns/op",
		"BenchmarkX-8 1000 111 ns/op 5":        "not complete",
		"BenchmarkX-8 1000 fast ns/op 5 B/op 1 allocs/op":                         "no number",
		"BenchmarkX-8 1000 NaN ns/op 5 B/op 1 allocs/op":                          "no number",
		"BenchmarkX-8 1000 111 ns/op -5 B/op 1 allocs/op":                         "no number",
		"\nBenchmarkX-8 1000 111 ns/op 5 B/op +Inf allocs/op":                     "line 2",
		"BenchmarkX-8 \tlog\n 1000\t 111 ns/op\n":                                 "-benchmem",
		"BenchmarkX-8 \tlog\nBenchmarkY-8 \t 1000\t 1 ns/op 5 B/op 1 allocs/op\n": `line 1, "BenchmarkX-8": the benchmark has no result`,
		"BenchmarkX-8 \tpanic: no\nFAIL\n":                                        "no result",
		"BenchmarkX-8 \t--- FAIL: BenchmarkX-8\n    x_test.go:6: no\n":            `"BenchmarkX-8": the benchmark failed`,
		"BenchmarkX-8 log\n 1000\t 111 ns/op\t 5 B/op\t 1 allocs/op\n":            "line 2: a result without the name",
	} {
		if got, err := ParseBench(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v %v", text, got, err)
		}
	}
}

func TestCompareBenchThreshold(t *testing.T) {
	for _, c := range []struct {
		before, after [3]float64
		threshold     float64
		mark          string
	}{
		{[3]float64{100, 64, 2}, [3]float64{107, 64, 2}, 7, ""}, // equal to the threshold is not above it
		{[3]float64{100, 64, 2}, [3]float64{107.1, 64, 2}, 7, "ns/op"},
		{[3]float64{100, 64, 2}, [3]float64{100, 128, 2}, 10, "B/op"},
		{[3]float64{100, 64, 2}, [3]float64{100, 64, 3}, 10, "allocs/op"},
		{[3]float64{100, 64, 2}, [3]float64{200, 128, 4}, 10, "ns/op, B/op, allocs/op"},
		{[3]float64{100, 64, 2}, [3]float64{10, 0, 0}, 0, ""},
		{[3]float64{100, 64, 2}, [3]float64{100, 64, 2}, 0, ""},
		{[3]float64{100, 0, 0}, [3]float64{100, 1, 1}, 1e300, "B/op, allocs/op"},
	} {
		lines, worse, err := CompareBench([]Bench{{"BenchmarkX", c.before}}, []Bench{{"BenchmarkX", c.after}}, c.threshold)
		if err != nil || len(lines) != 1 {
			t.Fatalf("%v: %v %v", c, lines, err)
		}
		_, mark, _ := strings.Cut(lines[0], "  worse: ")
		if mark != c.mark || (worse == 1) != (c.mark != "") {
			t.Errorf("%v: %d %s", c, worse, lines[0])
		}
	}
}

func TestCompareBenchLines(t *testing.T) {
	before := []Bench{{"a.BenchmarkX", [3]float64{1234567, 0.15000000000000002, 2}}, {"a.BenchmarkGone", [3]float64{}}}
	after := []Bench{{"b.BenchmarkX", [3]float64{}}, {"a.BenchmarkX", [3]float64{1234568, 0.15, 2}}}
	lines, worse, err := CompareBench(before, after, 10)
	want := []string{
		"a.BenchmarkX  ns/op 1234567 -> 1234568  B/op 0.15 -> 0.15  allocs/op 2 -> 2",
		"a.BenchmarkGone  not compared: only in the first file",
		"b.BenchmarkX  not compared: only in the second file",
	}
	if err != nil || worse != 0 || !slices.Equal(lines, want) {
		t.Errorf("%d %v\n%s", worse, err, strings.Join(lines, "\n"))
	}
}

func TestCompareBenchRefuses(t *testing.T) {
	x, y := []Bench{{Name: "BenchmarkX"}}, []Bench{{Name: "BenchmarkY"}}
	for _, threshold := range []float64{-1, math.NaN(), math.Inf(1)} {
		if _, _, err := CompareBench(x, x, threshold); err == nil || !strings.Contains(err.Error(), "threshold") {
			t.Errorf("%v: %v", threshold, err)
		}
	}
	if _, _, err := CompareBench(x, y, 10); err == nil || !strings.Contains(err.Error(), "in common") {
		t.Error(err)
	}
}
