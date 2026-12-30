package checks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/ports"
)

func TestReviewKeepsFindings(t *testing.T) {
	const answer = `{"verdict":"reject","findings":[
		{"file":"a.go","line":3,"severity":"major","problem":"off by one:\n\"i <= n\""},
		{"file":"b\u001b[31m.go","line":0,"severity":"minor","problem":"a \u202ename"}]}`
	s := &stub{answers: []string{answer}, model: "m2"}
	ev, _, err := review{env: reviewEnv(false)}.Check(t.Context(), ports.CheckIn{WriterModel: "m1", Sandbox: s, Models: s})
	if err != nil || len(ev) != 1 || ev[0].Result != "failed" {
		t.Fatal(ev, err)
	}
	var got []Finding
	if err := json.Unmarshal([]byte(ev[0].Findings), &got); err != nil {
		t.Fatal(err)
	}
	want := []Finding{{"a.go", 3, "major", "off by one:\n\"i <= n\""}, {"b.go", 0, "minor", "a name"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if want := "major a.go:3: off by one: \"i <= n\"\nminor b.go:0: a name"; ev[0].Log != want {
		t.Errorf("the log is %q, want %q", ev[0].Log, want)
	}
	// The audit log and external programs get the same fields as before.
	if b, err := json.Marshal(ev[0]); err != nil || strings.Contains(strings.ToLower(string(b)), `"findings"`) {
		t.Errorf("%s, %v", b, err)
	}
}
