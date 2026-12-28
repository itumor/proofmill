package ask

import "testing"

func TestJSON(t *testing.T) {
	type answer struct {
		Verdict  string   `json:"verdict"`
		Findings []string `json:"findings"`
	}
	for text, ok := range map[string]bool{
		`{"verdict":"approve","findings":["a","a"]}`:                true,
		"```json\n{\"verdict\":\"approve\",\"findings\":[]}\n```":   true,
		`{"verdict":"reject","findings":[],"Verdict":"approve"}`:    false,
		`{"verdict":"approve","findings":["a"],"finding\u017f":[]}`: false,
		`{"verdict":"approve","findings":["a"],"findingſ":[]}`:      false,
		`{"verdict":"approve","other":1}`:                           false,
		`{"verdict":"approve"} {"verdict":"reject"}`:                false,
		``: false,
	} {
		var a answer
		if err := JSON([]byte(text), &a); (err == nil) != ok {
			t.Errorf("%s: %v", text, err)
		}
	}
}
