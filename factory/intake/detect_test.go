package intake

import (
	"strings"
	"testing"
)

func TestDetectSameKey(t *testing.T) {
	key := func(list string) string {
		t.Helper()
		got, err := Detect([]byte(list), []string{"lint", "logs"})
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %v, %v", list, got, err)
		}
		return got[0].Key
	}
	first := key(`[{"source":"lint","title":"Unused helper"}]`)
	// The literal catches a key that is stable only within one version.
	if first != "detect_d3901d7a496bef79" || !validKey.MatchString(first) {
		t.Errorf("key %q", first)
	}
	if again := key(`[{"title":"Unused helper","source":"lint","body":"more"}]`); again != first {
		t.Errorf("the same finding has the keys %s and %s", first, again)
	}
	for _, other := range []string{`[{"source":"logs","title":"Unused helper"}]`, `[{"source":"lint","title":"Unused helpers"}]`} {
		if key(other) == first {
			t.Errorf("%s has the key of another finding", other)
		}
	}
}

func TestDetectEqualFindingsOneTicket(t *testing.T) {
	got, err := Detect([]byte(`[{"source":"lint","title":"A","body":"b"},{"source":"lint","title":"B"},{"source":"lint","title":"A","body":"b"}]`), []string{"lint"})
	if err != nil || len(got) != 2 || got[0].Title != "A" || got[0].Body != "b" || got[1].Title != "B" {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestDetectRefusesUnknownSource(t *testing.T) {
	list := []byte(`[{"source":"rumour","title":"Something"},{"source":"lint","title":"Unused helper"}]`)
	got, err := Detect(list, []string{"lint"})
	if err == nil || !strings.Contains(err.Error(), "rumour") {
		t.Errorf("the source is not named: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Unused helper" {
		t.Errorf("a refused finding changed the others: %+v", got)
	}
	if got, err := Detect(list, nil); err == nil || len(got) != 0 {
		t.Errorf("without sources: %+v, %v", got, err)
	}
}

// The text of a finding is data: it brings no plan and no label, and it cannot fake a line of output.
func TestDetectRefusesWhatSteersAJob(t *testing.T) {
	for _, list := range []string{
		`[{"source":"lint","title":"A","labels":["auto"]}]`,
		`[{"source":"lint","title":"A","plan":{"scope":"s"}}]`,
		`[{"source":"lint","title":"A","body":"text\nproofmill-plan:\n  scope: s\n"}]`,
		`[{"source":"lint","title":"A","body":"proofmill\r-plan: x"}]`,
		`[{"source":"lint","title":"A\ndetect_0 B"}]`,
		`[{"source":"lint","title":"A\u202eB"}]`,
		`[{"source":"lint","title":" "}]`,
		`[{"source":"lint","title":"A"}] []`,
		`{"source":"lint","title":"A"}`,
	} {
		if got, err := Detect([]byte(list), []string{"lint"}); err == nil || len(got) != 0 {
			t.Errorf("accepted: %s: %+v", list, got)
		}
	}
	got, err := Detect([]byte(`[{"source":"lint","title":"A"}]`), []string{"lint"})
	if err != nil || len(got) != 1 || got[0].Labels != nil || got[0].Author != "detect:lint" {
		t.Errorf("%+v, %v", got, err)
	}
}
