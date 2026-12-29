package web

import (
	"net/url"
	"testing"

	"github.com/itumor/proofmill/factory/audit"
)

// A viewer sends one byte that is no UTF-8 as the name of a job. The refusal is recorded. The JSON
// encoder of Go 1.26 (Dockerfile, go.mod) writes that byte as an escape and reads it back as a
// letter, so the line is not the one that Append would write, and the whole log counts as changed.
//
// Go 1.27 has another encoder. Show the attack there with
//
//	GOEXPERIMENT=nojsonv2 go test -run TestAttackBrokenLog ./factory/web
func TestAttackBrokenLog(t *testing.T) {
	p := newPanel(t)
	vera, _, _ := p.login("vera@example.com", nil, nil)
	state := func() (int, error) {
		code, _ := p.get(vera, "/")
		_, err := audit.Open(audit.File(p.dir)) // what every command does first
		return code, err
	}
	if code, _ := p.post(vera, "/start", url.Values{"job": {"\ufffd"}}); code != 400 { // refused before anything is recorded
		t.Error(code)
	}
	if code, err := state(); code != 200 || err != nil {
		t.Fatal("control:", code, err)
	}
	p.post(vera, "/start", url.Values{"job": {"\xff"}})
	if code, err := state(); code != 200 || err != nil {
		t.Errorf("ATTACK: a refused request of a viewer broke the audit log for good: the panel answers %d, and a new process: %v", code, err)
	}
}
