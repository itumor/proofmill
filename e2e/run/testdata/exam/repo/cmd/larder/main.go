// Command larder manages a pantry stored in a JSON file.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"example.com/larder"
)

const usage = `usage: larder [--file path] <command> [arguments]

commands:
  add <name> <qty> [--unit u] [--expires YYYY-MM-DD]
  use <name> <qty>
  remove <name>
  list
  expiring [--days n]
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one command and returns the exit code: 0 for success,
// 1 if the command failed and 2 if it was called wrongly.
func run(args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("larder", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }
	defFile := os.Getenv("LARDER_FILE")
	if defFile == "" {
		defFile = "larder.json"
	}
	file := global.String("file", defFile, "pantry file")
	if err := global.Parse(args); err != nil {
		return 2
	}
	rest := global.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := rest[0], rest[1:]

	p, err := larder.Load(*file)
	if err != nil {
		fmt.Fprintln(stderr, "larder:", err)
		return 1
	}

	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	save := false

	switch cmd {
	case "add":
		if len(rest) < 2 {
			return badUsage(stderr)
		}
		unit := fs.String("unit", "", "unit of the quantity")
		expires := fs.String("expires", "", "expiry date")
		if err := fs.Parse(rest[2:]); err != nil || fs.NArg() != 0 {
			return badUsage(stderr)
		}
		qty, err := strconv.Atoi(rest[1])
		if err != nil {
			return badUsage(stderr)
		}
		it := larder.Item{Name: rest[0], Qty: qty, Unit: *unit, Expires: *expires}
		if err := p.Add(it); err != nil {
			fmt.Fprintln(stderr, "larder:", err)
			return 1
		}
		save = true
	case "use":
		if len(rest) != 2 {
			return badUsage(stderr)
		}
		qty, err := strconv.Atoi(rest[1])
		if err != nil {
			return badUsage(stderr)
		}
		if err := p.Use(rest[0], qty); err != nil {
			fmt.Fprintln(stderr, "larder:", err)
			return 1
		}
		save = true
	case "remove":
		if len(rest) != 1 {
			return badUsage(stderr)
		}
		if err := p.Remove(rest[0]); err != nil {
			fmt.Fprintln(stderr, "larder:", err)
			return 1
		}
		save = true
	case "list":
		if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
			return badUsage(stderr)
		}
		printItems(stdout, p.List())
	case "expiring":
		days := fs.Int("days", 7, "how many days ahead to look")
		if err := fs.Parse(rest); err != nil || fs.NArg() != 0 {
			return badUsage(stderr)
		}
		printItems(stdout, p.Expiring(time.Now(), *days))
	default:
		fmt.Fprintf(stderr, "larder: unknown command %q\n", cmd)
		return badUsage(stderr)
	}

	if save {
		if err := p.Save(*file); err != nil {
			fmt.Fprintln(stderr, "larder:", err)
			return 1
		}
	}
	return 0
}

func badUsage(w io.Writer) int {
	fmt.Fprint(w, usage)
	return 2
}

func printItems(w io.Writer, items []larder.Item) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, it := range items {
		fmt.Fprintf(tw, "%s\t%d %s\t%s\n", it.Name, it.Qty, it.Unit, it.Expires)
	}
	tw.Flush()
}
