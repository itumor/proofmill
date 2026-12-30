package afterwards

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
)

// runIncidents runs the command as the command line does and returns what it printed.
func runIncidents(t *testing.T, features map[string]config.Feature) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	data := t.TempDir()
	runErr := command.All["incidents"].Run(t.Context(), command.Env{Config: &config.Config{Features: features}, Data: data}, nil)
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(data); err != nil || len(files) > 0 {
		t.Errorf("the command wrote into the data folder: %v %v", files, err)
	}
	return string(out), runErr
}

func incidentsFrom(source string, on bool) map[string]config.Feature {
	return map[string]config.Feature{"incidents": {On: on, Settings: map[string]any{"on": on, "source": source}}}
}

// alertSource answers every question with this status and body.
func alertSource(t *testing.T, status int, body string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("the source got %s with the token %q", r.Method, r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestIncidentsPrintsAFiringAlert(t *testing.T) {
	for _, x := range []struct{ name, body, want string }{
		{"one", `[{"labels":{"alertname":"ShopDown","severity":"page"},"startsAt":"2026-12-30T09:15:00.123+01:00"}]`,
			"```text\n2026-12-30T08:15:00Z  ShopDown\n```\n"},
		{"two", `[{"labels":{"alertname":"A"},"startsAt":"2026-12-30T08:15:00Z"},{"labels":{},"startsAt":"soon"}]`,
			"```text\n2026-12-30T08:15:00Z  A\nunknown time  (alert without a name)\n```\n"},
		{"hostile text", `[{"labels":{"alertname":"A\n` + "```" + `\n@all\u001b[2J \u202eB"},"startsAt":"2026-12-30T08:15:00Z"}]`,
			"````text\n2026-12-30T08:15:00Z  A ``` @all[2J B\n````\n"},
		{"none", `[]`, "no alert is firing\n"},
	} {
		out, err := runIncidents(t, incidentsFrom(alertSource(t, 200, x.body), true))
		if err != nil || out != x.want {
			t.Errorf("%s: %q, %v, want %q", x.name, out, err, x.want)
		}
	}
}

func TestIncidentsOffReadsNothing(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the source was asked")
	}))
	defer s.Close()
	for name, features := range map[string]map[string]config.Feature{"no entry": nil, "on: false": incidentsFrom(s.URL, false)} {
		out, err := runIncidents(t, features)
		if err != nil || !strings.HasPrefix(out, "incidents is off") {
			t.Errorf("%s: %q, %v", name, out, err)
		}
	}
}

func TestIncidentsUnknownIsNotHealthy(t *testing.T) {
	unknown := func(name, source string) {
		t.Helper()
		out, err := runIncidents(t, incidentsFrom(source, true))
		if err == nil {
			t.Errorf("%s: the command ended without an error", name)
		}
		if !strings.HasPrefix(out, "unknown") || strings.Count(out, "\n") != 1 {
			t.Errorf("%s: printed %q", name, out)
		}
		for _, wrong := range []string{"healthy", "no alert is firing", "key=abc"} {
			if strings.Contains(out, wrong) || err != nil && strings.Contains(err.Error(), wrong) {
				t.Errorf("%s: %q stands in %q, %v", name, wrong, out, err)
			}
		}
	}
	unknown("status 500", alertSource(t, 500, `[]`))
	unknown("status 404", alertSource(t, 404, `[]`))
	for _, body := range []string{``, `null`, `{}`, `healthy`, `[null]`, `["a"]`, `[] []`, `[{"labels":`} {
		unknown("body "+body, alertSource(t, 200, body))
	}

	other := alertSource(t, 200, `[]`)
	moved := httptest.NewServer(http.RedirectHandler(other, http.StatusFound))
	defer moved.Close()
	unknown("redirect", moved.URL)

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	unknown("no server", gone.URL+"/?key=abc")
}
