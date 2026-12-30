package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/ports"
)

func TestSampleJudge(t *testing.T) {
	p := newPanel(t)
	add := func(job, action string, detail any) {
		t.Helper()
		if _, err := p.s.log.Append("x", action, job, detail); err != nil {
			t.Fatal(err)
		}
	}
	for i, job := range []string{"S-1", "S-2", "S-3", "N-1"} {
		address := fmt.Sprintf("https://git.example.com/a/b/pull/%d", i+1)
		add(job, "gate.start", ports.Decision{Allow: true})
		add(job, "job.opened", map[string]any{"result": map[string]any{"requests": []string{address}}})
		if job != "N-1" {
			add(job, "sample.picked", map[string]any{"requests": []string{address}})
		}
	}
	form := func(job, answer, kind string) url.Values {
		return url.Values{"job": {job}, "answer": {answer}, "kind": {kind}}
	}
	const button = `action="/sample"`

	for _, who := range []string{"vera", "anna"} { // a viewer and an approver
		c, _, _ := p.login(who+"@example.com", nil, nil)
		if _, page := p.get(c, "/results"); strings.Contains(page, button) || !strings.Contains(page, `href="/job?key=S-1"`) || !strings.Contains(page, "Nothing is measured") {
			t.Error(who, "sees the buttons, or not the samples:", page)
		}
		for _, f := range []url.Values{form("S-1", "right", ""), form("S-1", "wrong", "other")} {
			if code, _ := p.post(c, "/sample", f); code != 403 {
				t.Error(who, f, code)
			}
		}
	}
	if code, _ := p.post(http.DefaultClient, "/sample", form("S-1", "right", "")); code != 401 {
		t.Error("nobody:", code)
	}
	otto, _, _ := p.login("otto@example.com", nil, nil)
	if code, _ := p.post(otto, "/sample", form("S-1", "right", ""), "Origin", "https://evil.example.com"); code != 403 {
		t.Error("a foreign page:", code)
	}
	if code, _ := p.get(otto, "/sample?job=S-1&answer=right"); code != 405 {
		t.Error("GET:", code)
	}
	for name, c := range map[string]struct {
		form url.Values
		want int
	}{
		"a job that is not picked":  {form("N-1", "right", ""), 409},
		"a job that nobody knows":   {form("X-1", "wrong", "other"), 409},
		"an unknown kind":           {form("S-1", "wrong", "no_such_kind"), 400},
		"wrong without a kind":      {form("S-1", "wrong", ""), 400},
		"no answer":                 {form("S-1", "", ""), 400},
		"right with a kind":         {form("S-1", "right", "other"), 400},
		"something that is no name": {form("<b>", "right", ""), 400},
	} {
		if code, text := p.post(otto, "/sample", c.form); code != c.want {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
	if n := p.count("sample.judged"); n != 0 {
		t.Fatal("refused answers were recorded:", n)
	}

	// An operator and an admin may, and each job gets one answer.
	_, page := p.get(otto, "/results")
	if strings.Count(page, button) != 6 || strings.Contains(page, `value="N-1"`) {
		t.Error("the buttons of three samples:", page)
	}
	for _, k := range autonomy.Kinds {
		if !strings.Contains(page, `<option value="`+k.Name+`">`+k.Text) {
			t.Error("the page does not offer", k.Name)
		}
	}
	if code, page := p.post(otto, "/sample", form("S-1", "wrong", "incomplete")); code != 200 || strings.Contains(page, `value="S-1"`) || !strings.Contains(page, "<strong>1 of 1</strong> judged sample ") {
		t.Error("operator:", code, page)
	}
	admin, _, _ := p.login("admin@example.com", nil, nil)
	if code, _ := p.post(admin, "/sample", form("S-1", "right", "")); code != 409 {
		t.Error("a second answer:", code)
	}
	if code, page := p.post(admin, "/sample", form("S-2", "right", "")); code != 200 || !strings.Contains(page, "<strong>1 of 2</strong> judged samples ") {
		t.Error("admin:", code, page)
	}
	var clicks sync.WaitGroup
	var codes [2]int
	for i := range codes { // two clicks at the same moment
		clicks.Go(func() {
			req, _ := http.NewRequest("POST", p.URL+"/sample", strings.NewReader(form("S-3", "right", "").Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", p.URL)
			if resp, err := otto.Do(req); err == nil {
				resp.Body.Close()
				codes[i] = resp.StatusCode
			}
		})
	}
	clicks.Wait()
	if codes != [2]int{200, 409} && codes != [2]int{409, 200} {
		t.Error("two clicks:", codes)
	}
	if n := p.count("sample.judged"); n != 3 {
		t.Error("answers in the log:", n)
	}

	recs, err := p.s.log.Records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		var a autonomy.Judged
		if r.Action == "sample.judged" && r.Job == "S-1" && (json.Unmarshal(r.Detail, &a) != nil || r.Actor != "otto@example.com" || a != (autonomy.Judged{Answer: "wrong", Kind: "incomplete"})) {
			t.Errorf("%s by %s", r.Detail, r.Actor)
		}
	}
	if _, page := p.get(otto, "/results"); strings.Contains(page, button) || !strings.Contains(page, "No sample waits") {
		t.Error("an answered sample still has buttons:", page)
	}
}
