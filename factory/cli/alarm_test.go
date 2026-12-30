package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/alarm"
	"github.com/itumor/proofmill/internal/waittest"
)

func TestWatchTellsWhatNeedsAPerson(t *testing.T) {
	old := alarmEvery
	alarmEvery = time.Millisecond
	t.Cleanup(func() { alarmEvery = old })
	asked, answers := make(chan string), make(chan int)
	over := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		select {
		case asked <- m.Text:
		case <-over:
			return
		}
		select {
		case status := <-answers:
			w.WriteHeader(status)
		case <-over:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(over) })
	t.Setenv(alarm.Variable, server.URL)

	x := watched(t)
	fail := func(job string) {
		t.Helper()
		if _, err := x.log().Append("test", "job.failed", job, map[string]any{"result": map[string]any{"reason": "words of a log"}}); err != nil {
			t.Fatal(err)
		}
	}
	one := x.turn("the first round")
	fail("T-1")
	text := waittest.Receive(t, asked, "the message")
	if !strings.Contains(text, "job T-1 ") || !strings.Contains(text, "needs a person") || strings.Contains(text, "words of a log") {
		t.Errorf("%q", text)
	}
	// The webhook has not answered yet, and the rounds go on.
	one.over <- 0
	two := x.turn("a round while the webhook is silent")
	if !two.gate.enter(t.Context()) {
		t.Error("no job may start:", two.gate.closed())
	}
	two.gate.leave()
	two.over <- 0
	waittest.Send(t, answers, http.StatusInternalServerError, "the answer of a broken server")
	if again := waittest.Receive(t, asked, "the second try"); again != text {
		t.Errorf("%q after %q", again, text)
	}
	waittest.Send(t, answers, http.StatusOK, "the answer")
	fail("T-2")
	if next := waittest.Receive(t, asked, "the message about another job"); !strings.Contains(next, "job T-2 ") {
		t.Errorf("T-1 is told again: %q", next)
	}
	waittest.Send(t, answers, http.StatusOK, "the answer")

	// Now nobody listens.
	server.Listener.Close()
	fail("T-3")
	x.turn("a round with a dead server").over <- 0
	x.turn("one more round").over <- 0
	x.turn("the last round")
	if err := x.end(); err != nil {
		t.Error(err)
	}
}
