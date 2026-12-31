// Package contract holds the Go form of contracts/*.json and validates documents against them.
package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	proofmill "github.com/itumor/proofmill"
)

type Ticket struct {
	Key    string   `json:"key"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Author string   `json:"author"`
	URL    string   `json:"url"`
	Labels []string `json:"labels,omitempty"`

	// Editors changed the text after the author. Only the gates need them.
	Editors []string `json:"-"`
	// Origin is there when the route merges at once, and only the gates need it.
	Origin *Origin `json:"-"`
}

// Origin says who wrote the text of a ticket, and whether it is the text that stood there when somebody
// set the label. Why is empty only when the tracker proves both.
type Origin struct {
	Server  string    `json:"server"` // whose accounts People are
	People  []string  `json:"people"` // the author first, then everybody who changed the text, and who set the label
	Text    string    `json:"text_sha256"`
	Labeled time.Time `json:"labeled,omitzero"`
	Why     string    `json:"why,omitempty"`
}

// TextHash names the title and the text of a ticket. Trackers change the ends of lines on the way.
func TextHash(title, body string) string {
	clean := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r", "")) }
	h := sha256.Sum256([]byte(clean(title) + "\x00" + clean(body)))
	return hex.EncodeToString(h[:])
}

type Change struct {
	Repo  string   `json:"repo"`
	Files []string `json:"files"`
}

type Check struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	Repo    string `json:"repo,omitempty"` // empty: every repo of the plan
	// Regression says that the check has to pass before and after the change.
	Regression bool `json:"regression,omitempty"`
}

type Plan struct {
	Scope            string   `json:"scope"`
	Changes          []Change `json:"changes"`
	RiskClass        string   `json:"risk_class"`
	AcceptanceChecks []Check  `json:"acceptance_checks"`
	ExpectedResult   string   `json:"expected_result"`
	Profile          string   `json:"profile,omitempty"`   // a name in model_choice.profiles; empty: the writer
	Behaviour        string   `json:"behaviour,omitempty"` // "unchanged" for a refactoring, which needs a regression check
	Remaining        string   `json:"remaining,omitempty"` // what is left of the ticket; empty: the plan does all of it
}

type Evidence struct {
	Name    string `json:"name"`
	Result  string `json:"result"` // passed, failed, skipped
	Summary string `json:"summary"`
	Log     string `json:"log,omitempty"`
	// Findings is the JSON array of what a reviewer found, for the next writer only. It stays out of the
	// audit log, and external programs do not know it.
	Findings string `json:"-"`
	// BrokenBefore says that the check was skipped because it fails before the change too, and FailedTests names
	// the tests that failed then, one in each line. External programs do not know them.
	BrokenBefore bool   `json:"-"`
	FailedTests  string `json:"-"`
}

type Limits struct {
	CPU      float64 `json:"cpu"`
	MemoryMB int     `json:"memory_mb"`
	TimeoutS int     `json:"timeout_s"`
	QuietS   int     `json:"-"` // the worker is stopped when it prints nothing for so long; 0 is off. External programs do not know it.
	USD      Amount  `json:"usd"`
}

// Amount is a number that may have no end. Infinity is the word none in JSON, which has no infinity.
// Whoever does not know the word refuses it, so nothing spends without a limit by mistake.
type Amount float64

// NoLimit is an Amount without an end.
var NoLimit = Amount(math.Inf(1))

func (a Amount) MarshalJSON() ([]byte, error) {
	if a == NoLimit {
		return []byte(`"none"`), nil
	}
	return json.Marshal(float64(a))
}

func (a *Amount) UnmarshalJSON(b []byte) error {
	if string(b) == `"none"` {
		*a = NoLimit
		return nil
	}
	return json.Unmarshal(b, (*float64)(a))
}

type Usage struct {
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	USD          float64 `json:"usd"`
	Measured     bool    `json:"measured"`
	// Estimated says that nobody sends a bill for USD: it is what the use would have cost.
	Estimated bool `json:"estimated,omitempty"`
}

// Add sums two figures. The sum is measured only if both are, or if one is empty.
func (u Usage) Add(v Usage) Usage {
	if u == (Usage{}) {
		return v
	}
	if v == (Usage{}) {
		return u
	}
	return Usage{u.InputTokens + v.InputTokens, u.OutputTokens + v.OutputTokens, u.USD + v.USD, u.Measured && v.Measured, u.Estimated || v.Estimated}
}

var (
	mu       sync.Mutex
	compiled = map[string]*jsonschema.Schema{}
)

// Validate checks v against contracts/<port>.json at $defs/<def>, for example ("plan", "status.out").
func Validate(port, def string, v any) error {
	return validate(port, "/$defs/"+def, v)
}

// ValidatePlan refuses, among others, a plan without acceptance checks.
// ChecksOf returns the acceptance checks of one repo.
func (p Plan) ChecksOf(repo string) []Check {
	var out []Check
	for _, c := range p.AcceptanceChecks {
		if c.Repo == "" || c.Repo == repo {
			out = append(out, c)
		}
	}
	return out
}

func ValidatePlan(p Plan) error {
	return validate("plan", "/$defs/status.out/properties/plan", p)
}

func validate(port, pointer string, v any) error {
	raw, err := proofmill.Contracts.ReadFile("contracts/" + port + ".json")
	if err != nil {
		return fmt.Errorf("no contract for port %q", port)
	}
	return ValidateJSON(port, raw, pointer, v)
}

var badValue = regexp.MustCompile(`(?s): '.*' does not match pattern`)

var badPlace = regexp.MustCompile(`^at '.*': invalid propertyName`)

// ValidateJSON checks v against one part of a schema. name identifies the schema in the cache.
func ValidateJSON(name string, schema []byte, pointer string, v any) error {
	s, err := compile(name, schema, pointer)
	if err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if err := s.Validate(doc); err != nil {
		lines := strings.Split(err.Error(), "\n")
		if len(lines) > 1 {
			lines = lines[1:] // the first line only repeats the schema address
		}
		for i := range lines {
			// The value may be a secret that somebody wrote in place of a reference.
			lines[i] = badValue.ReplaceAllString(strings.TrimPrefix(strings.TrimSpace(lines[i]), "- "), ": the value does not match pattern")
			// The library overwrites the place of a wrong name while it checks the rest.
			lines[i] = badPlace.ReplaceAllString(lines[i], "invalid propertyName")
		}
		return fmt.Errorf("%s: %s", name, strings.Join(lines, "; "))
	}
	return nil
}

func compile(name string, schema []byte, pointer string) (*jsonschema.Schema, error) {
	mu.Lock()
	defer mu.Unlock()
	id := "mem:///" + name + ".json"
	if s := compiled[id+pointer]; s != nil {
		return s, nil
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(id, doc); err != nil {
		return nil, err
	}
	s, err := c.Compile(id + "#" + pointer)
	if err != nil {
		return nil, err
	}
	compiled[id+pointer] = s
	return s, nil
}
