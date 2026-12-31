package web

import (
	"net/http/httptest"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// A browser sends the cookies of one port to every port of the same host. Two factories on one machine must not
// log each other out.
func TestTwoPanelsOnOneMachine(t *testing.T) {
	me := browser()
	var both []*panel
	for range 2 {
		c := &config.Config{Dir: t.TempDir(), Features: map[string]config.Feature{"gates": {On: true}, "audit": {On: true}, "sandbox": {On: true}}}
		srv := httptest.NewUnstartedServer(nil)
		s, err := newServer(t.Context(), command.Env{Config: c, Data: t.TempDir(), Actor: "local:ada"}, "http://"+srv.Listener.Addr().String(), true)
		if err != nil {
			t.Fatal(err)
		}
		srv.Config.Handler = s.handler()
		srv.Start()
		defer srv.Close()
		p := &panel{Server: srv, t: t, s: s}
		if code, _ := p.get(me, "/enter?word="+s.enter); code != 200 {
			t.Fatal(code)
		}
		both = append(both, p)
	}
	for i, p := range both {
		if code, _ := p.get(me, "/"); code != 200 {
			t.Errorf("panel %d lost its login: %d", i+1, code)
		}
	}
	both[0].post(me, "/logout", nil)
	if code, _ := both[1].get(me, "/"); code != 200 {
		t.Error("a logout of one panel ended the login of the other:", code)
	}
}
