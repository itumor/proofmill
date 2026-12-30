package intake

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/itumor/proofmill/factory/contract"
)

// finding is one problem or opportunity that a tool detected. It has no field for a plan or a label,
// and the reader refuses unknown ones, because its text is data and must not steer a job.
type finding struct {
	Source string `json:"source"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// Detect turns a JSON list of findings into tickets, in the order of the list. Findings with the same
// source and title are one ticket, and the first one gives the text. A finding that is refused does not
// stop the others: the tickets are valid also when the error is not nil. It writes nothing.
func Detect(list []byte, sources []string) ([]contract.Ticket, error) {
	var found []finding
	if err := readJSON(list, &found); err != nil {
		return nil, fmt.Errorf("the findings cannot be read: %w", err)
	}
	var out []contract.Ticket
	var refused []error
	seen := map[string]bool{}
	for i, f := range found {
		t, err := f.ticket(sources)
		if err != nil {
			refused = append(refused, fmt.Errorf("finding %d refused: %w", i+1, err))
			continue
		}
		if !seen[t.Key] {
			seen[t.Key] = true
			out = append(out, t)
		}
	}
	return out, errors.Join(refused...)
}

func (f finding) ticket(sources []string) (contract.Ticket, error) {
	if !slices.Contains(sources, f.Source) {
		return contract.Ticket{}, fmt.Errorf("the source %q is not in features.detect.sources", f.Source)
	}
	if strings.TrimSpace(f.Title) == "" {
		return contract.Ticket{}, errors.New("a finding needs a title")
	}
	if strings.ContainsFunc(f.Title, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return contract.Ticket{}, errors.New("the title holds a line break or a character that nobody sees")
	}
	// The file tracker takes a plan from the text of a ticket, and such a plan would skip the planner.
	if p, err := planInText(f.Body); p != nil || err != nil {
		return contract.Ticket{}, errors.New("the body holds a plan, and a finding cannot bring one")
	}
	return contract.Ticket{Key: f.key(), Title: f.Title, Body: f.Body, Author: "detect:" + f.Source}, nil
}

// key depends only on source and title. No tracker makes keys with this start, so a finding cannot
// take the branch of another ticket.
func (f finding) key() string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %q", f.Source, f.Title) // quoted, so that no two pairs give the same text
	return fmt.Sprintf("detect_%x", h.Sum(nil)[:8])
}

// Sources reads features.detect.sources from the settings of the feature.
func Sources(settings map[string]any) []string {
	list, _ := settings["sources"].([]any)
	var out []string
	for _, s := range list {
		if s, ok := s.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
