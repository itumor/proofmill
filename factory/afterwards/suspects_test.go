package afterwards

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// runSuspects runs the registered command and returns what it printed. The data folder must stay as it was.
func runSuspects(t *testing.T, data string, args ...string) (string, error) {
	t.Helper()
	before, _ := os.ReadFile(audit.File(data))
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := command.All["suspects"].Run(t.Context(), command.Env{Config: &config.Config{}, Data: data, Actor: "a", Role: "viewer"}, args)
	after, _ := os.ReadFile(audit.File(data))
	if !bytes.Equal(before, after) {
		t.Error("the command changed the audit log")
	}
	if files, _ := os.ReadDir(data); len(files) > 1 {
		t.Errorf("the command wrote files: %v", files)
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func suspectLog(t *testing.T) (string, func(action, job string, detail any)) {
	t.Helper()
	data := t.TempDir()
	log, err := audit.Open(audit.File(data))
	if err != nil {
		t.Fatal(err)
	}
	return data, func(action, job string, detail any) {
		t.Helper()
		if _, err := log.Append("test", action, job, detail); err != nil {
			t.Fatal(err)
		}
	}
}

func merge(url string, at time.Time) Followed {
	return Followed{Repo: "acme/app", URL: "https://git.example.com/acme/app/pulls/" + url, State: "merged", MergedAt: at}
}

func TestSuspects(t *testing.T) {
	data, add := suspectLog(t)
	now := time.Now().UTC()
	newer := merge("2", now.Add(-time.Hour))
	add("request.state", "shop-1", newer)
	add("request.state", "shop-1", newer)                           // the same request twice is one suspect
	add("request.state", "shop-2", merge("8", now.Add(-time.Hour))) // another job
	add("request.state", "shop-1", Followed{Repo: "acme/app", URL: "https://git.example.com/acme/app/pulls/7", State: "open"})
	add("after.broken", "shop-1", Seen{Job: "shop-1", Repo: "acme/app", State: "broken"})
	add("request.state", "shop-1", merge("1", now.Add(-2*time.Hour))) // recorded late, merged before the failure
	add("request.state", "shop-1", merge("3", now.Add(time.Hour)))
	add("after.broken", "shop-1", Seen{Job: "shop-1", Repo: "acme/app", State: "broken"}) // only the first one counts

	out, err := runSuspects(t, data, "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	first, second := strings.Index(out, "pulls/2"), strings.Index(out, "pulls/1")
	if first < 0 || second < first {
		t.Errorf("the newer merge is not first:\n%s", out)
	}
	if n := strings.Count(out, "/pulls/"); n != 2 {
		t.Errorf("%d merges instead of 2:\n%s", n, out)
	}
	for _, want := range []string{newer.MergedAt.Format(time.RFC3339) + "  acme/app  " + newer.URL, "only a hint", "wrong change", "proofmill timeline shop-1"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

// Not every forge says when it merged. Then the time of the record counts.
func TestSuspectsWithoutTheTimeOfTheMerge(t *testing.T) {
	data, add := suspectLog(t)
	add("request.state", "shop-1", merge("1", time.Time{}))
	add("request.state", "shop-1", merge("2", time.Time{}))
	add("after.broken", "shop-1", Seen{Repo: "acme/app"})
	add("request.state", "shop-1", merge("3", time.Time{}))
	out, err := runSuspects(t, data, "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	first, second := strings.Index(out, "pulls/2"), strings.Index(out, "pulls/1")
	if first < 0 || second < first || strings.Contains(out, "pulls/3") {
		t.Errorf("wrong order or a merge after the failure:\n%s", out)
	}
}

func TestSuspectsRefuses(t *testing.T) {
	data, add := suspectLog(t)
	add("request.state", "shop-1", merge("1", time.Now().Add(-time.Hour)))
	add("after.healthy", "shop-1", Seen{Repo: "acme/app"})
	add("after.broken", "shop-2", Seen{Repo: "acme/app"})
	add("request.state", "shop-2", merge("2", time.Now().Add(time.Hour)))
	for job, want := range map[string]string{
		"shop-1": "no broken record",
		"shop-2": "no merge before its first broken record",
		"1":      "did you mean shop-1?",
	} {
		out, err := runSuspects(t, data, job)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", job, err)
		}
		if !strings.Contains(out, "no suspect") || strings.Contains(out, "/pulls/") {
			t.Errorf("%s printed %q", job, out)
		}
	}
	for _, args := range [][]string{nil, {"shop-1", "shop-2"}} {
		if _, err := runSuspects(t, data, args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: %v", args, err)
		}
	}
}
