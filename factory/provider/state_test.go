package provider

import "testing"

// A program that is a forge may name the target of a request. An older one does not.
func TestTheTargetOfARequest(t *testing.T) {
	for more, want := range map[string]string{`,"base":"release"`: "release", "": ""} {
		p, _ := parse(t, `echo '{"output":{"state":"open","head":"0123456789012345678901234567890123456789","ci":"none","approvals":[],"conflict":true`+more+`}}'`, nil)
		s, err := (&forge{p: p, name: "f"}).State(t.Context(), "a/app", "1")
		if err != nil || s.Base != want || !s.Conflict {
			t.Errorf("%q: %+v, %v", more, s, err)
		}
	}
}
