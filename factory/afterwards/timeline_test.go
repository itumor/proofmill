package afterwards

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// runTimeline runs the registered command and returns what it printed. The data folder must stay as it was.
func runTimeline(t *testing.T, data string, args ...string) (string, error) {
	t.Helper()
	before, _ := os.ReadFile(audit.File(data))
	file := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	was := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = was }()
	failed := command.All["timeline"].Run(t.Context(), command.Env{Config: &config.Config{}, Data: data}, args)
	after, _ := os.ReadFile(audit.File(data))
	if files, _ := os.ReadDir(data); string(before) != string(after) || len(files) > 1 {
		t.Error("the command changed the data folder")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), failed
}

func inOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	rest := text
	for _, p := range parts {
		i := strings.Index(rest, p)
		if i < 0 {
			t.Errorf("%q is missing or too early in:\n%s", p, text)
			return
		}
		rest = rest[i+len(p):]
	}
}

func TestTimeline(t *testing.T) {
	data, add := suspectLog(t)
	now := time.Now().UTC()
	second := Followed{Repo: "acme/web", URL: "https://git.example.com/acme/web/pulls/2", State: "merged"}
	add("request.state", "shop-1", Followed{Repo: "acme/app", URL: merge("1", now).URL, State: "open"})
	add("request.state", "shop-1", Followed{Repo: "acme/app", URL: merge("7", now).URL, State: "closed"})
	add("request.state", "shop-1", second) // without its time at first
	add("request.state", "shop-1", merge("1", now.Add(-3*time.Hour)))
	second.MergedAt = now.Add(-2 * time.Hour)
	add("request.state", "shop-1", second)
	add("request.state", "shop-2", merge("8", now.Add(-time.Hour)))
	add("after.broken", "shop-2", Seen{Repo: "acme/other", Reason: "of another job"})
	add("after.unclear", "shop-1", Seen{Repo: "acme/web", Reason: "failed before too", Before: "failed"})
	add("after.broken", "shop-1", Seen{Repo: "acme/app", Reason: "the checks failed", Link: "https://ci.example.com/7",
		Signals: []Signal{{Kind: "http", Detail: "status 500"}}, Log: "first line\nFAIL \x1b[2JTestCart\nlast line"})
	add("usage", "shop-1", map[string]any{"usd": 1})
	add("main.rerun", "shop-1", Mended{Repo: "acme/app", Reason: waiting})
	add("main.rerun", "shop-1", Mended{Repo: "acme/app", Reason: "the checks cannot be started again"})
	add("main.ticket", "shop-1", Mended{Repo: "acme/app", URL: "https://git.example.com/acme/app/issues/5"})
	add("revert", "shop-1", map[string]any{"reason": "broken after the merge\n  of acme/app", "practised": false,
		"reverts": []Reverted{{Repo: "acme/app", URL: "https://git.example.com/acme/app/pulls/9"}, {Repo: "acme/web", Skipped: "it is not merged"}}})
	back := merge("9", now.Add(time.Hour))
	back.Reverts = true
	add("request.state", "shop-1", back)

	out, err := runTimeline(t, data, "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, out, "Timeline of job shop-1",
		now.Add(-3*time.Hour).Format(time.RFC3339)+"  merge   acme/app", "/pulls/1\n",
		now.Add(-2*time.Hour).Format(time.RFC3339)+"  merge   acme/web", "/pulls/2\n",
		"check   acme/web is unclear", "reason: failed before too", "checks of the commit before: failed",
		"check   acme/app is broken", "reason: the checks failed", "http not ok: status 500", "checks: https://ci.example.com/7",
		"    | first line\n    | FAIL [2JTestCart\n    | last line\n",
		"repair  acme/app: the rerun of the failed checks waits", "reason: "+waiting,
		"repair  acme/app: a rerun of the failed checks was tried", "reason: the checks cannot be started again",
		"repair  acme/app: a ticket orders the repair", "/issues/5\n",
		"revert  asked for\n", "reason: broken after the merge of acme/app", "draft for acme/app: https://git.example.com/acme/app/pulls/9", "no draft for acme/web: it is not merged",
		now.Add(time.Hour).Format(time.RFC3339)+"  merge   acme/app", "/pulls/9  (a revert)",
		"This is a draft", "Nothing was filed")
	if n := strings.Count(out, "  merge   "); n != 3 {
		t.Errorf("%d merges instead of 3:\n%s", n, out)
	}
	for _, other := range []string{"shop-2", "acme/other", "/pulls/8", "another job", "\x1b"} {
		if strings.Contains(out, other) {
			t.Errorf("%q does not belong into:\n%s", other, out)
		}
	}
}

func TestTimelineRefuses(t *testing.T) {
	data, add := suspectLog(t)
	add("request.state", "shop-1", merge("1", time.Now()))
	add("after.unclear", "shop-1", Seen{Repo: "acme/app"})
	add("after.broken", "shop-2", Seen{Repo: "acme/app"})
	for want, args := range map[string][]string{
		"job shop-1 has no broken record": {"shop-1"},
		"did you mean shop-2?":            {"2"},
		"job shop-9 has no broken record": {"shop-9"},
		"usage":                           nil,
		"usage: proofmill timeline":       {"shop-2", "shop-1"},
	} {
		if out, err := runTimeline(t, data, args...); err == nil || !strings.Contains(err.Error(), want) || out != "" {
			t.Errorf("%v: %v, printed %q", args, err, out)
		}
	}
}

// With targets, the look drafts the revert first and records what it saw after that.
func TestTimelineShowsTheCheckBeforeItsRevert(t *testing.T) {
	data, add := suspectLog(t)
	drafts := []Reverted{{Repo: "acme/app", URL: "https://git.example.com/acme/app/pulls/9"}}
	add("request.state", "shop-1", merge("1", time.Now().Add(-time.Hour)))
	add("revert", "shop-1", map[string]any{"reason": "a drill", "practised": true, "reverts": drafts})
	add("revert", "shop-1", map[string]any{"reason": brokenAfter + "acme/app", "reverts": drafts})
	add("after.broken", "shop-1", Seen{Repo: "acme/app", Reverts: drafts, Signals: []Signal{{Kind: "http", Detail: "status 500"}, {Kind: "pipeline", OK: true, Detail: "passed"}}, Commit: "abc"})
	out, err := runTimeline(t, data, "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, out, "merge   acme/app", "revert  asked for, as a planned exercise", "check   acme/app is broken", "http not ok: status 500", "pipeline ok: passed", "commit: abc", "revert  asked for\n", "draft for acme/app")
}

// When the draft fails, the look records no broken check, and the release broke all the same.
func TestTimelineOfARevertThatFailed(t *testing.T) {
	data, add := suspectLog(t)
	add("revert", "shop-1", map[string]any{"reason": brokenAfter + "acme/app", "error": "the push was refused", "reverts": []Reverted{{Repo: "acme/app"}}})
	add("revert", "shop-2", map[string]any{"reason": "requested by ann", "reverts": []Reverted{{Repo: "acme/app"}}})
	out, err := runTimeline(t, data, "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, out, "revert  asked for\n", "no draft for acme/app\n", "it stopped with an error: the push was refused")
	if out, err := runTimeline(t, data, "shop-2"); err == nil || out != "" {
		t.Errorf("a revert that a person asked for is no broken release: %v, printed %q", err, out)
	}
}

func TestDraftsNameTheTimeline(t *testing.T) {
	if body := revertBody(job{key: "shop-1"}, draft{}, "a reason", nil); !strings.Contains(body, " timeline shop-1 (only when a check saw it broken)\n") {
		t.Error(body)
	}
}
