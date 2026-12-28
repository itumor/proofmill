package intake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bot knows the secret and wants to be a person, to come back every day, or to leave the folder.
func TestAttackWebhook(t *testing.T) {
	const key, good = "0123456789abcdef", `{"title":"x","author":"bot"}`
	dir := filepath.Join(t.TempDir(), "tickets")
	os.Mkdir(dir, 0o700)
	h := receiver{dir, []byte(key)}
	for body, want := range map[string]int{
		`{"title":"x","author":"bot","Author":"rita","AUTHOR":"rita"}`:  201, // the last one wins, and it is marked
		`{"title":"x","author":"bot","Schedule":{"every":"1m"}}`:        400,
		`{"title":"x","author":"bot","schedule":{"every":60000000000}}`: 400,
		`{"title":"x","author":"bot","key":"/../../x"}`:                 400,
		`{"title":"x","author":"bot","key":"a.yaml\u0000"}`:             400,
		`{"title":"x","author":"bot","file":"../x"}`:                    400,
		`{"title":"x","author":"webhook:bot\"}","key":"q"}`:             201,
	} {
		if got := post(h, "POST", body, sign(key, body)); got != want {
			t.Errorf("%s: %d, want %d", body, got, want)
		}
	}
	for name, signature := range map[string]string{"upper case": strings.ToUpper(sign(key, good)), "no prefix": strings.TrimPrefix(sign(key, good), "sha256="),
		"sha1 name": strings.Replace(sign(key, good), "sha256", "sha1", 1), "two": sign("x", good) + "," + sign(key, good), "empty key": sign("", good)} {
		if got := post(h, "POST", good, signature); got != 401 {
			t.Errorf("signature, %s: %d", name, got)
		}
	}
	// Control: the right signature works, and the same delivery again makes no second ticket.
	for i, want := range []int{201, 200} {
		if got := post(h, "POST", good, sign(key, good)); got != want {
			t.Error("control: delivery", i+1, got)
		}
	}
	e, refused := fileRoute(dir)
	p, err := newIntake(e)
	if err != nil || len(*refused) > 0 {
		t.Fatal(err, *refused)
	}
	tickets := p.(*files).tickets
	if len(tickets) != 3 {
		t.Error("tickets:", len(tickets))
	}
	for k, tk := range tickets {
		if !strings.HasPrefix(tk.Author, "webhook:") || !strings.HasPrefix(k, "webhook_") {
			t.Errorf("a bot poses as a person: %s %s", k, tk.Author)
		}
	}
	if out, _ := os.ReadDir(filepath.Dir(dir)); len(out) != 1 {
		t.Error("a file outside the folder:", out)
	}
}
