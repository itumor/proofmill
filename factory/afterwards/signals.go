package afterwards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
)

// CommitCI is an optional method of a forge: the pipelines of one commit on the base branch.
type CommitCI interface {
	CommitCI(ctx context.Context, repo, commit string) (state, url string, err error) // none, pending, passed, failed
}

type builtin struct {
	forge  ports.Forge
	conn   config.Connection
	settle time.Duration
	retry  time.Duration
	argo   string // secret reference
	dir    string
	client *http.Client
	now    func() time.Time
	record func(action, job string, detail any) error // nil: nothing is kept
}

func newBuiltin(e ports.Env) (Watcher, error) {
	f, err := router.Forge(e)
	if err != nil {
		return nil, err
	}
	b := &builtin{forge: f, conn: e.Config.Connections[e.Route.To.Connection], settle: 10 * time.Minute, retry: 2 * time.Second, dir: e.Config.Dir,
		client: &http.Client{Timeout: 15 * time.Second}, now: time.Now, record: e.Record}
	if v, ok := e.Settings["settle_minutes"]; ok {
		n, ok := v.(float64)
		if !ok || n < 0 {
			return nil, errors.New("settle_minutes must be a number of minutes")
		}
		b.settle = time.Duration(n * float64(time.Minute))
	}
	b.argo, _ = e.Settings["argocd_token"].(string)
	return b, nil
}

type verdict int

const (
	pending verdict = iota // no answer yet
	good
	failing // broken, unless it still has time to settle
	broken  // broken at once: waiting cannot change it
)

// Watch asks every target once. Missing evidence is "pending" and never leads to a revert.
func (b *builtin) Watch(ctx context.Context, in WatchIn) (WatchOut, error) {
	if err := contract.Validate("after_merge", "watch.in", in); err != nil {
		return WatchOut{}, err
	}
	settled := !b.now().Before(in.Merged.Add(b.settle))
	out := WatchOut{State: "healthy"}
	for _, t := range in.Targets {
		var v verdict
		var detail string
		switch t.Kind {
		case "pipeline":
			v, detail = b.pipeline(ctx, in)
		case "http":
			v, detail = b.http(ctx, in.Repo, t)
		case "argocd":
			var err error
			if v, detail, err = b.argocd(ctx, in, t.Ref); err != nil {
				return WatchOut{}, err
			}
		case "terraform_state":
			v, detail = b.terraform(ctx, t.Ref, in.Merged)
		}
		// Before the time to settle is over, a good answer may still come from the old version.
		if !settled && v != broken && v != pending {
			detail += " (waiting until " + in.Merged.Add(b.settle).UTC().Format(time.RFC3339) + ")"
			v = pending
		}
		out.Signals = append(out.Signals, Signal{Kind: t.Kind, OK: v == good, Detail: t.Ref + ": " + detail})
		switch {
		case v >= failing:
			out.State = "broken"
		case v == pending && out.State == "healthy":
			out.State = "pending"
		}
	}
	return out, nil
}

func (b *builtin) pipeline(ctx context.Context, in WatchIn) (verdict, string) {
	var state, url string
	var err error
	if f, ok := b.forge.(CommitCI); ok {
		state, url, err = f.CommitCI(ctx, in.Repo, in.Commit)
	} else {
		state, url, err = b.giteaCI(ctx, in)
	}
	if err != nil {
		return pending, err.Error()
	}
	switch state {
	case "passed":
		return good, "passed " + url
	case "failed":
		return broken, "failed " + url
	}
	return pending, "state " + state
}

// giteaCI stands in until the forges have CommitCI.
func (b *builtin) giteaCI(ctx context.Context, in WatchIn) (string, string, error) {
	if b.conn.Type != "gitea" {
		return "", "", errors.New("this forge cannot tell the pipeline of a commit yet")
	}
	token, err := config.Secret(b.conn.Token)
	if err != nil {
		return "", "", err
	}
	web := strings.TrimRight(b.conn.URL, "/")
	_, body, err := b.get(ctx, web+"/api/v1/repos/"+in.Repo+"/commits/"+in.Commit+"/status", "token "+token)
	if err != nil {
		return "", "", err
	}
	var s struct {
		State      string
		TotalCount int `json:"total_count"`
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return "", "", errors.New("the forge did not answer with JSON")
	}
	url := web + "/" + in.Repo + "/commit/" + in.Commit
	switch {
	case s.TotalCount == 0:
		return "none", url, nil
	case s.State == "success":
		return "passed", url, nil
	case s.State == "failure" || s.State == "error":
		return "failed", url, nil
	}
	return "pending", url, nil
}

func (b *builtin) get(ctx context.Context, url, auth string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return 0, nil, err
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err == nil && resp.StatusCode/100 != 2 {
		err = errors.New(resp.Status)
	}
	return resp.StatusCode, body, err
}

func (b *builtin) http(ctx context.Context, repo string, t Target) (verdict, string) {
	for try := 1; ; try++ { // one lost packet is no broken release
		code, body, err := b.get(ctx, t.Ref, "")
		missing := err == nil && !bytes.Contains(body, []byte(t.Expect)) // never without expect
		if err == nil && !missing {
			return good, fmt.Sprintf("status %d", code)
		}
		if try == 3 || ctx.Err() != nil {
			if missing {
				known := b.secrets(repo)
				return failing, fmt.Sprintf("status %d, expected text: %s, seen text: %s", code, excerpt(t.Expect, known), excerpt(string(body), known))
			}
			return failing, err.Error()
		}
		select {
		case <-ctx.Done():
		case <-time.After(b.retry):
		}
	}
}

// secrets are the tokens that the watch itself holds.
func (b *builtin) secrets(repo string) []string {
	_, _, known := b.forge.Remote(repo)
	if b.argo != "" {
		if token, err := config.Secret(b.argo); err == nil {
			known = append(slices.Clone(known), token)
		}
	}
	return known
}

const excerptBytes = 500 // two of them fit into the detail of a signal

// excerpt makes one short line of a text. Secrets go before the cut, because nothing recognizes a
// part of one afterwards.
func excerpt(text string, known []string) string {
	text = oneLine(strings.ToValidUTF8(patch.Hide(text, known), "\uFFFD"))
	if text == "" {
		return "(empty)"
	}
	if len(text) > excerptBytes {
		text = strings.ToValidUTF8(text[:excerptBytes], "") + " [cut]"
	}
	return text
}

// healthyAction is the record of a healthy release. It does not start with "after.", because such a
// record is a state of the job.
const healthyAction = "release.healthy"

// release is what ran when an Argo CD application was healthy and synced.
type release struct {
	Repo     string `json:"repo"`
	Ref      string `json:"ref"`
	Revision string `json:"revision"`
}

// revision is a commit, a tag or a chart version. Anything else is not fit for the log and a terminal.
var revision = regexp.MustCompile(`^[!-~]{1,200}$`)

// argocd reads one application, for example https://argocd.example.com/api/v1/applications/shop. It
// records the revision of a healthy answer, also before the time to settle is over. An error means that
// the audit log failed.
func (b *builtin) argocd(ctx context.Context, in WatchIn, url string) (verdict, string, error) {
	auth, token := "", ""
	if b.argo != "" {
		var err error
		if token, err = config.Secret(b.argo); err != nil {
			return pending, err.Error(), nil
		}
		auth = "Bearer " + token
	}
	_, body, err := b.get(ctx, url, auth)
	if err != nil {
		return pending, err.Error(), nil // Argo CD itself is away, which says nothing about the release
	}
	var app struct {
		Status struct {
			Sync           struct{ Status, Revision string }
			Health         struct{ Status, Message string }
			OperationState struct{ Phase, Message string }
		}
	}
	if err := json.Unmarshal(body, &app); err != nil || app.Status.Health.Status == "" {
		return pending, "the answer is no Argo CD application", nil
	}
	s := app.Status
	detail := oneLine(fmt.Sprintf("health %s, sync %s, revision %s, last operation %s. %s %s",
		s.Health.Status, s.Sync.Status, s.Sync.Revision, s.OperationState.Phase, s.Health.Message, s.OperationState.Message))
	switch {
	case s.Health.Status == "Degraded" || s.Health.Status == "Missing" || s.OperationState.Phase == "Failed" || s.OperationState.Phase == "Error":
		return failing, detail, nil
	case s.Health.Status == "Healthy" && s.Sync.Status == "Synced":
		if b.record != nil && revision.MatchString(s.Sync.Revision) && patch.FindSecret([]byte(s.Sync.Revision), []string{token}) == "" {
			if err := b.record(healthyAction, in.Job, release{Repo: in.Repo, Ref: url, Revision: s.Sync.Revision}); err != nil {
				return pending, detail, err
			}
		}
		return good, detail, nil
	}
	return pending, detail, nil
}

// terraform reads the JSON form of a plan (`terraform show -json` or `tofu show -json`) that the
// owner's own pipeline made after the merge. The factory never runs Terraform here, because that
// needs cloud credentials.
func (b *builtin) terraform(ctx context.Context, ref string, merged time.Time) (verdict, string) {
	var body []byte
	var err error
	if strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://") {
		_, body, err = b.get(ctx, ref, "")
	} else {
		if !filepath.IsAbs(ref) {
			ref = filepath.Join(b.dir, ref)
		}
		body, err = os.ReadFile(ref)
	}
	if err != nil {
		return pending, err.Error()
	}
	p, err := readPlan(body)
	if err != nil {
		return pending, err.Error()
	}
	if !p.Timestamp.After(merged) {
		return pending, "the plan is older than the merge"
	}
	if p.Errored {
		return failing, "the plan ended with an error"
	}
	var names []string
	for _, d := range p.drift() {
		names = append(names, d.Address)
	}
	if len(names) > 0 {
		return failing, fmt.Sprintf("%d resources differ from the code: %s", len(names), strings.Join(names, ", "))
	}
	return good, "no drift"
}

// plan is the JSON form of a Terraform or OpenTofu plan.
type plan struct {
	FormatVersion string `json:"format_version"`
	Timestamp     time.Time
	Errored       bool
	Drift         []change `json:"resource_drift"`
	Changes       []change `json:"resource_changes"`
}

type change struct {
	Address string
	Change  struct{ Actions []string }
}

func readPlan(body []byte) (p plan, err error) {
	if err := json.Unmarshal(body, &p); err != nil {
		return plan{}, errors.New("this is no plan in JSON form")
	}
	if p.FormatVersion == "" {
		return plan{}, errors.New("this is no plan in JSON form, because it has no format_version")
	}
	return p, nil
}

// differs is a resource that is not as the code says.
type differs struct {
	Address string
	Outside []string // what happened to it without the code
	Planned []string // what an apply would do
}

// drift lists the resources that differ from the code. The watch after a merge and `proofmill drift` both use it.
func (p plan) drift() (out []differs) {
	add := func(all []change, to func(*differs) *[]string) {
		for _, c := range all {
			if !slices.ContainsFunc(c.Change.Actions, func(a string) bool { return a != "no-op" && a != "read" }) {
				continue
			}
			i := slices.IndexFunc(out, func(d differs) bool { return d.Address == c.Address })
			if i < 0 {
				i, out = len(out), append(out, differs{Address: c.Address})
			}
			for _, a := range c.Change.Actions { // an address can stand there twice, with an old object that is still to be deleted
				if known := to(&out[i]); !slices.Contains(*known, a) {
					*known = append(*known, a)
				}
			}
		}
	}
	add(p.Drift, func(d *differs) *[]string { return &d.Outside })
	add(p.Changes, func(d *differs) *[]string { return &d.Planned })
	return out
}
