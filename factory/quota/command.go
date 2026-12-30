package quota

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/itumor/proofmill/factory/command"
)

func init() {
	command.All["quota"] = command.Command{Help: "how much of the limits of Claude, Codex and the API keys is used, as last reported [--json]; asks no provider", Run: run}
}

func run(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("quota", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "for a program")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := command.None(fs.Args()); err != nil {
		return err
	}
	now := time.Now()
	all, err := All(e.Data, e.Config, now)
	if err != nil {
		return err
	}
	return show(os.Stdout, all, now, *asJSON)
}

func show(to io.Writer, all []Limit, now time.Time, asJSON bool) error {
	type entry struct {
		Limit
		Reported bool `json:"reported"`
		Over     bool `json:"started_again"` // after the report, so the share is an old one
	}
	list := []entry{}
	for _, l := range all {
		list = append(list, entry{l, l.Reported(), l.Over(now)})
	}
	if asJSON {
		return json.NewEncoder(to).Encode(map[string]any{"limits": list})
	}
	w := tabwriter.NewWriter(to, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PROVIDER\tLIMIT\tUSED\tSTARTS AGAIN\tLAST SEEN")
	for _, l := range list {
		kind := l.Window
		if l.Key {
			kind = strings.TrimSpace(kind + " (API key)")
		}
		if !l.Reported {
			fmt.Fprintf(w, "%s\t%s\tnot reported\t\t\n", l.Provider, kind)
			continue
		}
		used, reset := "not reported", "not reported"
		if l.Used != nil {
			used = fmt.Sprintf("%d %%", l.Percent())
		}
		if !l.Reset.IsZero() {
			reset = l.Reset.Format("2006-01-02 15:04 UTC")
		}
		if l.Over && !l.Key && l.Used != nil { // an API key is full again all the time
			used += " before it started again"
		}
		ago := strings.TrimSuffix(max(now.Sub(l.Seen), 0).Truncate(time.Minute).String(), "0s")
		if ago == "" {
			ago = "less than a minute"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s ago\n", l.Provider, kind, used, reset, ago)
	}
	return w.Flush()
}
