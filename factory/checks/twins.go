package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/patch"
	"github.com/itumor/proofmill/factory/plan/ask"
	"github.com/itumor/proofmill/factory/results"
)

const (
	twinsDir   = ".proofmill/twins"
	twinsHosts = "hosts.json" // the hosts that may have a stand-in
	maxTwin    = 1 << 20      // bytes of one file
	maxTwins   = 100          // route files of one repo, because all answers stay in memory
)

func init() {
	command.All["twins"] = command.Command{NoConfig: true, Run: twinsCommand,
		Help: "check DIR: list the recorded routes in DIR/" + twinsDir + " and refuse every file that a stand-in cannot use; only reads"}
}

func twinsCommand(_ context.Context, _ command.Env, args []string) error {
	if len(args) != 2 || args[0] != "check" || strings.HasPrefix(args[1], "-") {
		return errors.New("usage: twins check DIR")
	}
	t, refused, err := ReadTwins(args[1])
	if err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(t.routes)) {
		fmt.Println(key, t.routes[key].Status)
	}
	for _, line := range refused {
		fmt.Println(line)
	}
	if len(refused) > 0 {
		return fmt.Errorf("files refused: %d", len(refused))
	}
	return nil
}

// Twins answers with the recorded routes of a repo, in place of the real services. It opens no connection.
type Twins struct {
	routes map[string]twinRoute // by host, method and path
	missed atomic.Int64
}

type twinRoute struct {
	Method      string `json:"method"` // empty means GET
	Path        string `json:"path"`   // with the query, exactly as the client sends it
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
}

func twinKey(host, method, target string) string {
	return strings.ToLower(host) + " " + method + " " + target
}

// ServeHTTP gives the recorded answer. Without one it says 404 and counts the request.
func (t *Twins) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := (&url.URL{Host: r.Host}).Hostname() // the port is that of the stand-in
	route, ok := t.routes[twinKey(host, r.Method, r.URL.RequestURI())]
	if !ok {
		t.missed.Add(1)
		http.Error(w, "no route is recorded for this request", http.StatusNotFound)
		return
	}
	w.Header()["Content-Type"] = nil // without a recorded type, net/http must not guess one
	if route.ContentType != "" {
		w.Header().Set("Content-Type", route.ContentType)
	}
	w.WriteHeader(route.Status)
	_, _ = io.WriteString(w, route.Body)
}

// Missed is the number of requests that had no recorded route.
func (t *Twins) Missed() int64 { return t.missed.Load() }

// ReadTwins reads the route files of a repo, which are untrusted. Each line of refused names a file and the
// reason, and no route of such a file is in the result. The lines are fit for a terminal.
func ReadTwins(repo string) (t *Twins, refused []string, err error) {
	root, err := os.OpenRoot(repo) // no symbolic link of the repo leads out of it
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	list, err := fs.ReadDir(root.FS(), twinsDir)
	if err != nil {
		return nil, nil, err
	}
	var hosts []string
	if err := readTwin(root, twinsHosts, &hosts); err != nil {
		return nil, nil, errors.New(refusal(twinsHosts, err))
	}
	for _, h := range hosts {
		if !hostName.MatchString(h) {
			return nil, nil, errors.New(refusal(twinsHosts, fmt.Errorf("%.100q is not a host name in small letters without a port", h)))
		}
	}
	t = &Twins{routes: map[string]twinRoute{}}
	files := 0
	for _, entry := range list {
		if entry.Name() == twinsHosts || !strings.EqualFold(path.Ext(entry.Name()), ".json") {
			continue
		}
		if files++; files > maxTwins {
			return nil, nil, fmt.Errorf("%s has more than %d route files", twinsDir, maxTwins)
		}
		if err := t.add(root, entry.Name(), hosts); err != nil {
			refused = append(refused, refusal(entry.Name(), err))
		}
	}
	if files == 0 { // an empty list would look like a valid answer
		return nil, nil, fmt.Errorf("there is no route file in %s", twinsDir)
	}
	return t, refused, nil
}

// refusal is one line. The name and the reason can hold text of the repo.
func refusal(name string, err error) string {
	return results.Plain("refused " + twinsDir + "/" + patch.Hide(name, nil) + ": " + patch.Hide(err.Error(), nil))
}

var (
	hostName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	methodName = regexp.MustCompile(`^[A-Z]+$`)
	targetText = regexp.MustCompile(`^/[!-~]*$`)
)

// add takes all routes of one file, or none.
func (t *Twins) add(root *os.Root, name string, hosts []string) error {
	var file struct {
		Host   string      `json:"host"`
		Routes []twinRoute `json:"routes"`
	}
	if err := readTwin(root, name, &file); err != nil {
		return err
	}
	if !slices.Contains(hosts, file.Host) {
		return fmt.Errorf("the host %.100q is not declared in %s", file.Host, twinsHosts)
	}
	if len(file.Routes) == 0 {
		return errors.New("it has no routes")
	}
	routes := map[string]twinRoute{}
	for i, r := range file.Routes {
		if r.Method == "" {
			r.Method = http.MethodGet
		}
		key := twinKey(file.Host, r.Method, r.Path)
		_, here := routes[key]
		_, before := t.routes[key]
		err := r.check()
		if err == nil && (here || before) {
			err = errors.New("another route has the same host, method and path")
		}
		if err != nil {
			return fmt.Errorf("route %d: %w", i+1, err)
		}
		routes[key] = r
	}
	maps.Copy(t.routes, routes)
	return nil
}

func (r twinRoute) check() error {
	u, err := url.ParseRequestURI(r.Path)
	wrong := errors.New("path must start with / and be written as in a request, with % for special characters")
	if err != nil || !targetText.MatchString(r.Path) || u.RequestURI() != r.Path {
		return wrong
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil { // the scan below would miss a part of it
		return wrong
	}
	lines := []string{r.Path, u.Path, r.ContentType, r.Body}
	for name, values := range query { // one line for each, in the form that the scan knows
		for _, v := range values {
			lines = append(lines, strings.ToUpper(name)+"="+v)
		}
	}
	if kind := patch.FindSecret([]byte(strings.Join(lines, "\n")), nil); kind != "" {
		return fmt.Errorf("it holds a %s; record an answer without one", kind)
	}
	if !methodName.MatchString(r.Method) {
		return errors.New("method must be a word in capitals")
	}
	if r.Status < 200 || r.Status > 599 {
		return errors.New("status must be between 200 and 599")
	}
	if r.Body != "" && (r.Status == http.StatusNoContent || r.Status == http.StatusNotModified) {
		return fmt.Errorf("an answer with status %d has no body", r.Status)
	}
	if r.ContentType != "" {
		if _, _, err := mime.ParseMediaType(r.ContentType); err != nil {
			return errors.New("content_type is not a media type")
		}
	}
	return nil
}

// readTwin reads one JSON document of the folder into v.
func readTwin(root *os.Root, name string, v any) error {
	name = path.Join(twinsDir, name)
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() { // a link hides which file counts, and a pipe never ends
		return errors.New("it is not a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxTwin+1))
	switch {
	case err != nil:
		return err
	case len(b) > maxTwin:
		return fmt.Errorf("it is larger than %d bytes", maxTwin)
	case !utf8.Valid(b):
		return errors.New("its text is not UTF-8")
	case !json.Valid(b): // it also limits how deep a document goes
		return errors.New("it is not one JSON document")
	}
	return ask.JSON(b, v)
}
