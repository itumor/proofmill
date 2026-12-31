// Package intake connects trackers (feature 1). Polling alone is enough: the orchestrator asks the
// tracker, and an event that arrives twice is still one ticket with one key.
package intake

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
)

func init() {
	config.Trackers = append(config.Trackers, "file", "jira", "github", "gitlab", "gitea", "linear")
	ports.Register("intake", "builtin", newIntake)
}

func newIntake(e ports.Env) (ports.Intake, error) {
	conn := e.Config.Tracker(e.Route)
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
	Scope            string            `yaml:"scope" json:"scope"`
	Files            []string          `yaml:"files" json:"files"`     // in the first repo of the route
	Changes          []contract.Change `yaml:"changes" json:"changes"` // or: files by repo
	RiskClass        string            `yaml:"risk_class" json:"risk_class"`
	AcceptanceChecks []contract.Check  `yaml:"acceptance_checks" json:"acceptance_checks"`
	ExpectedResult   string            `yaml:"expected_result" json:"expected_result"`
	Profile          string            `yaml:"profile" json:"profile"`     // empty: the writer
	Behaviour        string            `yaml:"behaviour" json:"behaviour"` // unchanged, or empty
	// What is left of the ticket, as it stands there: a text would not tell an empty field from none.
	Remaining     yaml.Node       `yaml:"remaining" json:"-"`
	RemainingJSON json.RawMessage `yaml:"-" json:"remaining,omitempty"` // a webhook stores the plan, and none has to stay none
}

// remaining refuses a blank text, because without the field the merge closes the ticket.
func (p *planText) remaining() (text string, err error) {
	switch {
	case !p.Remaining.IsZero():
		err = p.Remaining.Decode(&text)
	case p.RemainingJSON != nil:
		err = json.Unmarshal(p.RemainingJSON, &text)
	default:
		return "", nil
	}
	if err != nil {
		return "", errors.New("remaining in the plan has to be one text")
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("remaining in the plan is blank: say what is left of the ticket, or leave the field out")
	}
	return text, nil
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
	left, err := p.remaining()
	if err != nil {
		return nil, err
	}
	return &contract.Plan{Scope: p.Scope, Changes: changes, RiskClass: p.RiskClass,
		AcceptanceChecks: p.AcceptanceChecks, ExpectedResult: p.ExpectedResult, Profile: p.Profile, Behaviour: p.Behaviour, Remaining: left}, nil
}

// planKey starts the plan in the text of a ticket. The plan is every indented line after it, so it
// works in a code block of any tracker and without one.
const planKey = "proofmill-plan:"

var (
	// The start can stand behind the start of a block in Jira or Markdown.
	anyPlan = regexp.MustCompile("^\\s*(\\{\\w+[^}]*\\}|```+\\w*)?\\s*[\"']?proofmill-plan[\"']?\\s*:")
	// lostLine is a line that belongs to the plan above it but is not indented with spaces.
	lostLine = regexp.MustCompile(`^(- *(name|repo|command|regression|files|\{)|(scope|files|changes|risk_class|acceptance_checks|expected_result|profile|behaviour|remaining) *:|[\x{85}\x{a0}\x{2000}-\x{200b}\x{202f}\x{3000}])`)
	// hidden is text that ends inside something that a tracker does not show: a comment in HTML, an
	// attribute of a tag, or the title of a link definition.
	hidden   = regexp.MustCompile(`(?s)<!--([^-]|-[^-]|--[^>])*-?-?$|<[a-zA-Z/][^<>]*=\s*["'][^<>]*$|(^|\n) {0,3}\[[^\]]+\]:\s*\S+\s*["'(]([^\n]|\n[^\n])*\n?$`)
	blockEnd = regexp.MustCompile(`\s*\{(code|noformat)\}\s*$`)
)

// planInText refuses what it cannot read for sure. Half a plan would hide checks from people.
func planInText(text string) (*planText, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	start := slices.IndexFunc(lines, anyPlan.MatchString)
	if start < 0 {
		return nil, nil
	}
	if strings.TrimRight(lines[start], " \t") != planKey {
		return nil, fmt.Errorf("%s must stand alone at the start of its line", planKey)
	}
	if hidden.MatchString(strings.Join(lines[:start], "\n") + "\n") {
		return nil, errors.New("the plan stands in a comment, a tag or a link of the ticket, where readers do not see it")
	}
	end := start + 1
	// A comment may start at the left, and a tab gives an error from the YAML reader.
	for end < len(lines) && (strings.TrimSpace(lines[end]) == "" || strings.ContainsRune(" \t#", rune(lines[end][0]))) {
		end++
	}
	if slices.ContainsFunc(lines[end:], anyPlan.MatchString) {
		return nil, errors.New("the ticket has more than one plan")
	}
	if end < len(lines) && (lostLine.MatchString(lines[end]) || strings.TrimSpace(lines[end-1]) != "" && strings.HasPrefix(lines[end], "- ")) {
		return nil, fmt.Errorf("the plan ends before %q, which is not indented", lines[end])
	}
	for strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	lines[end-1] = blockEnd.ReplaceAllString(lines[end-1], "")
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

// authorities holds the private certificate authorities, for the address host:port that they are for.
var authorities = struct {
	sync.Mutex
	of map[string]*x509.CertPool
}{of: map[string]*x509.CertPool{}}

// trustCA adds a private certificate authority for the host of one connection. Sortie's adapters copy
// the default transport and have no setting of their own, so the default transport picks the
// authority by address. The authority of one server must not vouch for another one.
// ponytail: not for a server behind an HTTP proxy, where the transport makes the TLS connection
// itself and then knows only the public authorities.
func trustCA(file, endpoint string) error {
	pem, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	address := strings.ToLower(net.JoinHostPort(u.Hostname(), port))
	authorities.Lock()
	defer authorities.Unlock()
	pool := authorities.of[address]
	if pool == nil {
		if pool, err = x509.SystemCertPool(); err != nil {
			pool = x509.NewCertPool()
		}
	}
	pool = pool.Clone()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s contains no certificate", file)
	}
	authorities.of[address] = pool
	t := http.DefaultTransport.(*http.Transport)
	if t.DialTLSContext != nil { // dialTLS sees a new authority by itself, and other goroutines use the transport by now
		return nil
	}
	t = t.Clone()
	t.DialTLSContext = dialTLS
	http.DefaultTransport = t
	return nil
}

func dialTLS(ctx context.Context, network, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	authorities.Lock()
	pool := authorities.of[strings.ToLower(address)] // nil: the authorities of the system
	authorities.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{ServerName: host, RootCAs: pool, NextProtos: []string{"http/1.1"}}}
	return d.DialContext(ctx, network, address)
}
