// Package policy reads the policy file: who has which role, how people log in, and which plans
// need a person. Without a file the built-in role table applies, and only the admin of the panel can
// log in, with a password.
package policy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

type File struct {
	Version int `yaml:"version"`
	Login   struct {
		Issuer       string `yaml:"issuer"`
		ClientID     string `yaml:"client_id"`
		ClientSecret string `yaml:"client_secret"` // env:, file: or exec:, empty for a public client
		Claim        string `yaml:"claim"`         // email (default) or sub
	} `yaml:"login"`
	People []Person `yaml:"people"`
	// PlanApproval lists the change classes whose plan a person approves before work starts.
	// "all" means every class.
	PlanApproval []string `yaml:"plan_approval"`

	ID string `yaml:"-"` // version and content hash, written into every decision
}

type Person struct {
	ID   string   `yaml:"id"`   // value of the login claim
	Role string   `yaml:"role"` // empty: may ask for work in a tracker, but has no access here
	Also []string `yaml:"also"` // names of the same person in trackers
}

var allowed = map[string][]string{
	"viewer":   {"read"},
	"operator": {"read", "start", "cancel"},
	"approver": {"read", "approve"},
	"admin":    {"read", "start", "cancel", "approve", "configure"},
}

func builtin() *File { return &File{ID: "builtin-1"} }

// fold makes one name of its spellings. Letters outside ASCII stay as they are, because some of them
// turn into ASCII ones and then name somebody else.
func fold(s string) string {
	s = strings.TrimSpace(s)
	if strings.ContainsFunc(s, func(r rune) bool { return r > 127 }) {
		return s
	}
	return strings.ToLower(s)
}

// Load reads the file that features.gates.policy names.
func Load(c *config.Config) (*File, error) {
	set := c.Feature("gates").Settings
	external := slices.ContainsFunc(c.Feature("gates").Names(), func(n string) bool { return strings.HasPrefix(n, "exec:") })
	for k := range set {
		// The schema accepts any key here. A misspelt "policy" must not mean "no policy". An external
		// provider next to this one has settings of its own, which only its program knows.
		if !external && !slices.Contains([]string{"on", "provider", "policy"}, k) {
			return nil, fmt.Errorf("features.gates has no setting %q", k)
		}
	}
	v, ok := set["policy"]
	if !ok {
		return builtin(), nil
	}
	name, _ := v.(string)
	if name == "" {
		return nil, errors.New("features.gates.policy must be the path of a file")
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(c.Dir, name)
	}
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	f, err := parse(b)
	if err != nil {
		return nil, fmt.Errorf("policy %s: %w", name, err)
	}
	return f, nil
}

func parse(b []byte) (*File, error) {
	f := &File{}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(f); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("it holds more than one document")
	}
	if f.Version < 1 {
		return nil, errors.New("version must be 1 or higher")
	}
	if f.Login.Claim == "" {
		f.Login.Claim = "email"
	}
	// Other claims, such as preferred_username, can be changed by their owner.
	if f.Login.Claim != "email" && f.Login.Claim != "sub" {
		return nil, errors.New("login.claim must be email or sub")
	}
	if f.Login.Issuer != "" {
		u, err := url.Parse(f.Login.Issuer)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && Loopback(u.Hostname()))) {
			return nil, errors.New("login.issuer must be an https address")
		}
		if f.Login.ClientID == "" {
			return nil, errors.New("login.client_id is missing")
		}
	}
	owner := map[string]string{}
	for _, p := range f.People {
		if p.Role != "" && allowed[p.Role] == nil {
			return nil, fmt.Errorf("%s has the unknown role %q", p.ID, p.Role)
		}
		names := map[string]bool{}
		for _, n := range append([]string{p.ID}, p.Also...) {
			names[fold(n)] = true
		}
		for n := range names {
			if n == "" {
				return nil, errors.New("a person has an empty name")
			}
			if owner[n] != "" {
				return nil, fmt.Errorf("the name %q belongs to %s and to %s", n, owner[n], p.ID)
			}
			owner[n] = p.ID
		}
	}
	h := sha256.Sum256(b)
	f.ID = fmt.Sprintf("v%d-%s", f.Version, hex.EncodeToString(h[:6]))
	return f, nil
}

// Loopback reports whether host is this machine.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// Current loads the policy and compares it with the one in the audit log. A changed file needs a
// higher version number, and each new version is recorded.
func Current(c *config.Config, log string, record func(action, job string, detail any) error) (*File, error) {
	f, err := Load(c)
	if err != nil {
		return nil, err
	}
	recs, err := audit.Read(log)
	if err != nil {
		return nil, err
	}
	type entry struct {
		Policy  string `json:"policy"`
		Version int    `json:"version"`
		Content *File  `json:"content"`
	}
	highest, id := 0, ""
	for _, r := range recs {
		var e entry
		if r.Action != "policy" || json.Unmarshal(r.Detail, &e) != nil {
			continue
		}
		if id == "" || e.Version > highest {
			highest, id = e.Version, e.Policy
		}
	}
	if f.ID == id {
		return f, nil
	}
	if highest > 0 && f.Version == 0 {
		return nil, fmt.Errorf("features.gates.policy is gone, but version %d of a policy file was in use", highest)
	}
	if highest > 0 && f.Version <= highest {
		return nil, fmt.Errorf("the policy file changed, but its version %d is not higher than %d", f.Version, highest)
	}
	return f, record("policy", "", entry{f.ID, f.Version, f})
}

// Person returns who uses name as login or in a tracker.
func (f *File) Person(name string) (Person, bool) {
	name = fold(name)
	for _, p := range f.People {
		if name != "" && slices.ContainsFunc(append([]string{p.ID}, p.Also...), func(n string) bool { return fold(n) == name }) {
			return p, true
		}
	}
	return Person{}, false
}

// LoginOf returns the person who logged in as id. A tracker name is not a login.
func (f *File) LoginOf(id string) (Person, bool) {
	p, ok := f.Person(id)
	if !ok || p.Role == "" {
		return Person{}, false
	}
	// Upper and lower case differ in sub. In an address they do not, but some letters outside
	// ASCII turn into ASCII ones, so those must match exactly.
	ascii := !strings.ContainsFunc(id, func(r rune) bool { return r > 127 })
	return p, p.ID == id || (f.Login.Claim == "email" && ascii && fold(p.ID) == fold(id))
}

func (f *File) decide(allow bool, reason string) ports.Decision {
	return ports.Decision{Allow: allow, Reason: reason, Policy: f.ID}
}

// Authorize denies everything that the role table does not name.
func (f *File) Authorize(r ports.AuthRequest) ports.Decision {
	if fold(r.Actor) == "" {
		return f.decide(false, "no actor")
	}
	if !slices.Contains(allowed[r.Role], r.Action) {
		return f.decide(false, fmt.Sprintf("role %s may not %s", r.Role, r.Action))
	}
	if r.Action == "approve" {
		if fold(r.Requester) == "" {
			return f.decide(false, "the job has no known requester")
		}
		actor, requester := fold(r.Actor), fold(r.Requester)
		if len(f.People) > 0 {
			// The tracker and the login know the same person by different names.
			a, okA := f.Person(actor)
			q, okQ := f.Person(requester)
			if !okA || !okQ {
				return f.decide(false, fmt.Sprintf("the policy file does not say who %q is, so nobody can approve this job", r.Requester))
			}
			actor, requester = fold(a.ID), fold(q.ID)
		}
		if strings.EqualFold(actor, requester) { // without a list of people any likeness counts
			return f.decide(false, "the requester cannot approve the same job")
		}
	}
	return f.decide(true, fmt.Sprintf("role %s may %s", r.Role, r.Action))
}

// NeedsPerson reports whether a person has to approve plans of this class.
func (f *File) NeedsPerson(class string) bool {
	return slices.Contains(f.PlanApproval, "all") || slices.Contains(f.PlanApproval, class)
}

// Unsafe is set by the start flag --unsafe. Only with it may sandbox, gates or audit be off.
var Unsafe bool

// Warning is the text that every page and report shows in unsafe mode, or "".
func Warning(c *config.Config) string {
	var off []string
	for _, port := range []string{"sandbox", "gates", "audit"} {
		if !c.Feature(port).On {
			off = append(off, port)
		}
	}
	switch {
	case len(off) > 0:
		return "UNSAFE MODE. Switched off: " + strings.Join(off, ", ") + "."
	case Unsafe:
		return "UNSAFE MODE. Nothing is switched off yet."
	}
	return ""
}
