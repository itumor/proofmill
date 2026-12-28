// Package intake connects trackers (feature 1). Polling alone is enough: the orchestrator asks the
// tracker, and an event that arrives twice is still one ticket with one key.
package intake

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/contract"
	"github.com/sortie-ai/sortie/factory/ports"
)

func init() {
	config.Trackers = append(config.Trackers, "file", "jira", "github", "gitlab", "gitea", "linear")
	ports.Register("intake", "builtin", newIntake)
}

func newIntake(e ports.Env) (ports.Intake, error) {
	conn := e.Config.Connections[e.Route.From.Connection]
	switch conn.Type {
	case "file":
		return newFiles(e, conn)
	case "jira", "github", "gitlab", "gitea", "linear":
		return newTracker(e, conn)
	}
	return nil, fmt.Errorf("no tracker of type %s", conn.Type)
}

// planText is a plan as a person writes it in a ticket.
type planText struct {
	Scope            string            `yaml:"scope"`
	Files            []string          `yaml:"files"`   // in the first repo of the route
	Changes          []contract.Change `yaml:"changes"` // or: files by repo
	RiskClass        string            `yaml:"risk_class"`
	AcceptanceChecks []contract.Check  `yaml:"acceptance_checks"`
	ExpectedResult   string            `yaml:"expected_result"`
}

// plan checks nothing that the router checks: unknown and repeated repos are refused there.
func (p *planText) plan(repos []string) (*contract.Plan, error) {
	if p == nil {
		return nil, nil
	}
	changes := p.Changes
	if len(p.Files) > 0 {
		if len(changes) > 0 {
			return nil, errors.New("the plan has files and changes, use one of them")
		}
		changes = []contract.Change{{Repo: repos[0], Files: p.Files}}
	}
	return &contract.Plan{Scope: p.Scope, Changes: changes, RiskClass: p.RiskClass,
		AcceptanceChecks: p.AcceptanceChecks, ExpectedResult: p.ExpectedResult}, nil
}

// planKey starts the plan in the text of a ticket. The plan is every indented line after it, so it
// works in a code block of any tracker and without one.
const planKey = "proofmill-plan:"

func planInText(text string) (*planText, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	is := func(l string) bool { return strings.TrimRight(l, " \t") == planKey }
	start := slices.IndexFunc(lines, is)
	if start < 0 {
		return nil, nil
	}
	end := start + 1
	for end < len(lines) && (strings.TrimSpace(lines[end]) == "" || lines[end][0] == ' ') {
		end++
	}
	if slices.ContainsFunc(lines[end:], is) {
		return nil, errors.New("the ticket has more than one plan")
	}
	var doc struct {
		Plan *planText `yaml:"proofmill-plan"`
	}
	dec := yaml.NewDecoder(strings.NewReader(strings.Join(lines[start:end], "\n")))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("the plan in the ticket cannot be read: %w", err)
	}
	if doc.Plan == nil {
		return nil, errors.New("the plan in the ticket is empty")
	}
	return doc.Plan, nil
}

var validKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// trustCA adds a private certificate authority for all connections of this process that use the
// default transport. Sortie's adapters copy that transport and have no setting of their own.
// ponytail: process-wide; per connection once Sortie's httpkit takes a certificate pool.
func trustCA(file string) error {
	pem, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{}
	}
	pool := t.TLSClientConfig.RootCAs
	if pool == nil {
		if pool, err = x509.SystemCertPool(); err != nil {
			pool = x509.NewCertPool()
		}
	}
	pool = pool.Clone()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s contains no certificate", file)
	}
	t.TLSClientConfig.RootCAs = pool
	http.DefaultTransport = t
	return nil
}
