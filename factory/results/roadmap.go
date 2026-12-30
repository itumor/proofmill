package results

import (
	"context"
	"flag"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/command"
)

// sections are the parts of the roadmap, in order. A job with any other outcome is left out.
var sections = []struct {
	name string
	of   []Outcome
}{
	{"Next", []Outcome{Waiting}},
	{"In progress", []Outcome{Running}},
	{"Shipped", []Outcome{Good, Unchecked, Broke}},
}

func roadmap(_ context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("roadmap", flag.ContinueOnError)
	days := fs.Int("days", 30, "tickets that began in the last days")
	if err := parse(fs, args, days); err != nil {
		return err
	}
	recs, err := records(e.Data)
	if err != nil {
		return err
	}
	now := time.Now()
	_, err = io.WriteString(os.Stdout, Roadmap(Of(recs, e.Config, now), now, *days))
	return err
}

// Roadmap returns the jobs that began in the last days as Markdown, in the order in which they come.
func Roadmap(jobs []*Job, now time.Time, days int) string {
	since := now.AddDate(0, 0, -days)
	var b strings.Builder
	for i, s := range sections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("## " + s.name + "\n")
		first := true
		for _, j := range jobs {
			if j.Began.Before(since) || !slices.Contains(s.of, j.Outcome) {
				continue
			}
			if first {
				b.WriteString("\n")
				first = false
			}
			b.WriteString(j.item() + "\n")
		}
	}
	return b.String()
}

// item is the line of the job in the roadmap.
func (j *Job) item() string {
	line := "- **" + markdown(j.Key) + "**"
	if title := markdown(j.title); title != "" {
		line += " " + title
	}
	for _, u := range j.Requests {
		// A log from before the factory followed its requests knows only that all of them were merged.
		if j.Outcome.Merged() || j.seen[u].State == "merged" {
			line += " " + link(u)
		}
	}
	return line
}

var special = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
	"<", `\<`, ">", `\>`, "#", `\#`, "|", `\|`, "~", `\~`, "&", `\&`, "$", `\$`)

// markdown keeps text of others on one line and from being read as Markdown.
func markdown(s string) string {
	return special.Replace(strings.Join(strings.Fields(Plain(s)), " "))
}

// link makes a web address clickable. Anything else stays text.
func link(u string) string {
	u = Plain(u)
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") || strings.ContainsAny(u, " <>") {
		return markdown(u)
	}
	return "<" + u + ">"
}
