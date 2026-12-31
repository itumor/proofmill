package web

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/ports"
)

// Doctor returns the problems of the project with index n, as the doctor command does. That package
// cannot be imported from here. Without it the panel shows no button. It must take every credential
// out of its texts.
var Doctor func(ctx context.Context, e command.Env, n int) []string

// Notes returns what the doctor command says about that project and is no problem, such as a repo without a test.
// It ends when ctx does. Without it the panel shows no notes.
var Notes func(ctx context.Context, e command.Env, n int) []string

// A person waits for the answer, and many proxies in front of a panel give up after a minute. First
// the questions end, so that the page names the server that is silent. What ignores that is left alone.
const (
	doctorAsks  = 50 * time.Second
	doctorWaits = 55 * time.Second
)

func (s *server) mayAsk(v *visit) bool {
	return s.doctor != nil && v.may(ports.AuthRequest{Action: "start"}).Allow
}

// checkProject asks the tracker and the forge of one project whether the settings work.
func (s *server) checkProject(v *visit) {
	e := s.current()
	n, err := strconv.Atoi(v.r.PostFormValue("n"))
	if err != nil || n < 0 || n >= len(e.Config.Routes) {
		s.say(v.w, http.StatusNotFound, "There is no such project.")
		return
	}
	if s.doctor == nil {
		s.say(v.w, http.StatusNotImplemented, "This panel cannot check a project. Use the doctor command.")
		return
	}
	who := v.who.ID
	s.mu.Lock()
	busy := s.checking[who]
	s.checking[who] = true
	s.mu.Unlock()
	if busy {
		s.say(v.w, http.StatusConflict, "A check that you started still runs. It ends within a minute; try again then.")
		return
	}
	// Not the context of the request: the read timeout of the server ends that one earlier.
	ctx, stop := context.WithTimeout(s.life, doctorAsks)
	type answer struct{ problems, notes []string }
	found := make(chan answer, 1)
	go func() {
		out := answer{problems: s.doctor(ctx, e, n)}
		if s.notes != nil {
			out.notes = s.notes(ctx, e, n)
		}
		stop()
		s.mu.Lock()
		delete(s.checking, who) // only now, so that nobody piles up checks that do not end
		s.mu.Unlock()
		found <- out
	}()
	late := time.NewTimer(doctorWaits)
	defer late.Stop()
	data := map[string]any{"N": n, "Route": n + 1}
	select {
	case out := <-found:
		data["Problems"], data["Notes"] = out.problems, out.notes
	case <-late.C:
		data["Late"] = true
	}
	s.form(v, http.StatusOK, "checked", "Check of "+routeName(e.Config.Routes[n]), data)
}
