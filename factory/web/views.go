package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/autonomy"
	"github.com/sortie-ai/sortie/factory/gates/policy"
	"github.com/sortie-ai/sortie/factory/ports"
)

type row struct {
	Job, State, At, Reason string
	Requests               []string
	USD                    float64
	NoPrice                bool // a model call without a price is in it
}

// Weakened names the protecting features that are switched off.
func Weakened(c *config.Config) []string {
	var out []string
	for _, port := range []string{"sandbox", "gates", "audit"} {
		if !c.Feature(port).On {
			out = append(out, port)
		}
	}
	return out
}

func (s *server) show(v *visit, page, title string, data map[string]any) {
	data["Title"], data["Page"], data["Who"] = title, page, v.who
	data["Unsafe"], data["Off"] = Unsafe, strings.Join(Weakened(s.env.Config), ", ")
	var b bytes.Buffer
	if err := s.pages.ExecuteTemplate(&b, page, data); err != nil {
		s.fail(v.w, err)
		return
	}
	v.w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v.w.Write(b.Bytes())
}

// may asks without a record, to decide which buttons a page shows.
func (v *visit) may(q ports.AuthRequest) ports.Decision {
	q.Actor, q.Role = v.who.ID, v.who.Role
	return v.policy.Authorize(q)
}

// rows returns every job with its latest state, newest first.
func rows(recs []audit.Record) []*row {
	jobs := map[string]*row{}
	var out []*row
	for _, r := range recs {
		state, ended := strings.CutPrefix(r.Action, "job.")
		if r.Action != "gate.start" && r.Action != "usage" && !ended {
			continue
		}
		j := jobs[r.Job]
		if j == nil {
			j = &row{Job: r.Job}
			jobs[r.Job] = j
			out = append(out, j)
		}
		switch {
		case r.Action == "gate.start":
			j.State, j.At, j.Reason = "running", when(r.At), ""
		case ended:
			var d struct {
				Result struct {
					Requests []string `json:"requests"`
					Reason   string   `json:"reason"`
				} `json:"result"`
			}
			json.Unmarshal(r.Detail, &d)
			j.State, j.At, j.Reason = state, when(r.At), d.Result.Reason
			if len(d.Result.Requests) > 0 {
				j.Requests = d.Result.Requests
			}
		default:
			var d audit.Spend
			json.Unmarshal(r.Detail, &d)
			j.USD += d.Usage.USD
			j.NoPrice = j.NoPrice || !d.Usage.Measured
		}
	}
	slices.Reverse(out)
	return out
}

func when(at string) string {
	t, _ := time.Parse(time.RFC3339Nano, at)
	return t.Format("2006-01-02 15:04 UTC")
}

func (s *server) queue(v *visit) {
	s.mu.Lock()
	running, last := s.running, s.lastRun
	s.mu.Unlock()
	s.show(v, "queue", "Queue", map[string]any{"Jobs": rows(v.recs), "Waiting": len(policy.Open(v.recs)), "Running": running, "Last": last,
		"MayStart": s.start != nil && v.may(ports.AuthRequest{Action: "start"}).Allow})
}

func (s *server) job(v *visit) {
	key := v.r.FormValue("key")
	list := rows(v.recs)
	i := slices.IndexFunc(list, func(j *row) bool { return j.Job == key })
	if i < 0 {
		http.Error(v.w, "No such job.", http.StatusNotFound)
		return
	}
	type line struct {
		Seq                       int
		At, Actor, Action, Detail string
	}
	var lines []line
	for _, r := range v.recs {
		if r.Job == key {
			var b bytes.Buffer
			json.Indent(&b, r.Detail, "", "  ")
			lines = append(lines, line{r.Seq, when(r.At), r.Actor, r.Action, b.String()})
		}
	}
	merged := slices.ContainsFunc(autonomy.Replay(v.recs, false).Units, func(u *autonomy.Unit) bool { return u.Job == key && u.Merged })
	s.show(v, "job", "Job "+key, map[string]any{"Job": list[i], "Lines": lines,
		"MayRevert": merged && v.may(ports.AuthRequest{Action: "cancel"}).Allow})
}

func (s *server) approvals(v *visit) {
	type item struct {
		policy.Wanted
		Hash string
		Can  ports.Decision
	}
	var items []item
	for _, w := range policy.Open(v.recs) {
		items = append(items, item{w, w.Hash(), v.may(ports.AuthRequest{Action: "approve", Job: w.Job, Requester: w.Requester, Class: w.Plan.RiskClass})})
	}
	s.show(v, "approvals", "Approvals", map[string]any{"Items": items})
}

func (s *server) cost(v *visit) {
	type day struct {
		Day     string
		USD     float64
		NoPrice bool
	}
	var days []*day
	for _, r := range v.recs {
		var d audit.Spend
		if r.Action != "usage" || json.Unmarshal(r.Detail, &d) != nil || len(r.At) < 10 {
			continue
		}
		if len(days) == 0 || days[len(days)-1].Day != r.At[:10] {
			days = append(days, &day{Day: r.At[:10]})
		}
		last := days[len(days)-1]
		last.USD += d.Usage.USD
		last.NoPrice = last.NoPrice || !d.Usage.Measured
	}
	slices.Reverse(days)
	var jobs []*row
	for _, j := range rows(v.recs) {
		if j.USD > 0 || j.NoPrice {
			jobs = append(jobs, j)
		}
	}
	c := s.env.Config
	s.show(v, "cost", "Cost", map[string]any{"Days": days, "Jobs": jobs,
		"Limits": fmt.Sprintf("Limits: %.2f US dollars for each run, %.2f for each day (UTC).", c.Limit("usd_per_run"), c.Limit("usd_per_day"))})
}
