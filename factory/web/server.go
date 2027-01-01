// Package web is the panel: queue, job page, approvals and cost. It is the one place where the
// factory knows who somebody is, because people log in. The pages are plain HTML and
// work without a script; the one script only loads a page again when the log grew. Everything they
// show about jobs comes from the audit log.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/itumor/proofmill/factory/afterwards"
	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/control"
	"github.com/itumor/proofmill/factory/gates/autonomy"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/ports"
	"github.com/itumor/proofmill/factory/router"
	"github.com/itumor/proofmill/factory/trace"
)

// Start handles every waiting ticket once, as the run command does. That package cannot be imported
// from here. Without it the panel shows no start button.
var Start func(ctx context.Context, actor, role string) error

//go:embed page.html first.html results.html style.css live.js
var embedded embed.FS

const (
	sessionAge = 8 * time.Hour
	loginAge   = 10 * time.Minute
	askedAge   = time.Minute // from a refused page to /login, which the browser opens at once
)

type server struct {
	env      command.Env
	log      *audit.Log
	public   *url.URL
	start    func(ctx context.Context, actor, role string) error
	look     func(ctx context.Context, e command.Env, o afterwards.Options) error
	doctor   func(ctx context.Context, e command.Env, n int) []string
	notes    func(ctx context.Context, e command.Env, n int) []string
	undo     func(ctx context.Context, e command.Env, job string, practised bool) ([]afterwards.Reverted, error)
	undoing  sync.Mutex
	pages    *template.Template
	life     context.Context // ends with the panel
	provider *oidc.Provider  // nil without a login server
	door     *door           // the login with a password, or nil

	// ponytail: sessions live in memory, so a restart logs everybody out.
	answering sync.Mutex
	mu        sync.Mutex
	sessions  map[string]session
	key       []byte // signs unfinished logins
	running   bool
	lastRun   string
	checking  map[string]bool // who waits for the check of a project
	revision  string          // of the settings file that env.Config comes from
	broken    bool            // the settings file has a mistake, and env.Config is the last good one
	first     bool            // there is no settings file yet, and this panel writes it

	lists  *lists     // the models that the providers offer
	saving sync.Mutex // one change of the settings after the other
	enter  string     // the unused word of the link, only with --local
	local  bool
}

type session struct {
	id      string // value of the login claim
	issuer  string
	claim   string
	print   string // of the password, for a login with one
	expires time.Time
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newServer(ctx context.Context, e command.Env, public string, local bool) (*server, error) {
	if !guarded(e.Config) {
		return nil, errors.New("the panel needs the features gates and audit")
	}
	u, err := url.Parse(public)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && policy.Loopback(u.Hostname()))) {
		return nil, errors.New("--url must be an https address, or http on this machine")
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("--url must end after the host, because the panel answers only at the root of a host")
	}
	// The way a browser writes the host.
	u.Host = strings.TrimSuffix(strings.ToLower(u.Host), map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return nil, err
	}
	s := &server{env: e, log: log, public: u, start: Start, look: afterwards.Look, undo: afterwards.Undo, doctor: Doctor, notes: Notes, checking: map[string]bool{}, life: ctx, sessions: map[string]session{}, key: []byte(random()), local: local, lists: newLists()}
	s.first = local && e.File != "" && config.Missing(e.File)
	s.reload()
	p, err := s.policy()
	if err != nil {
		return nil, err
	}
	if local {
		s.enter = random()
	} else if p.Login.Issuer == "" {
		if err := s.openDoor(); err != nil {
			return nil, err
		}
	} else if s.provider, err = oidc.NewProvider(ctx, p.Login.Issuer); err != nil {
		return nil, err
	}
	s.pages, err = template.New("").Funcs(template.FuncMap{"t": clean, "when": when, "clock": clock, "short": short, "web": func(s string) bool { return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") }, "is": func(b *bool) bool { return b != nil && *b }, "number": number, "stamp": func(t time.Time) string { return t.UTC().Format(time.RFC3339) }, "usd": money, "endless": func(v float64) bool { return math.IsInf(v, 1) }}).Funcs(resultFuncs).ParseFS(embedded, "page.html", "first.html", "results.html")
	if err == nil {
		_, err = s.pages.Parse(loginHTML)
	}
	return s, err
}

func guarded(c *config.Config) bool { return c.Feature("gates").On && c.Feature("audit").On }

// current is the environment with the newest good settings.
func (s *server) current() command.Env {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.env
}

func (s *server) config() *config.Config { return s.current().Config }

// reload takes over a changed settings file, so that the pages show what the next run will do.
func (s *server) reload() {
	e := s.current()
	if e.Load == nil || e.File == "" {
		return
	}
	if s.fresh() && config.Missing(e.File) {
		s.mu.Lock()
		s.broken = false // a file with a mistake may have come and gone
		s.mu.Unlock()
		return
	}
	rev, err := config.Revision(e.File, s.changes())
	s.mu.Lock()
	same := err == nil && rev == s.revision && (s.broken || !e.Config.WantsDark()) // the log can end the dark without a new file
	s.mu.Unlock()
	if same {
		return
	}
	c, err2 := e.Load()
	if err = errors.Join(err, err2); err == nil && !guarded(c) {
		err = errors.New("the panel needs the features gates and audit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision, s.broken = rev, err != nil
	if err != nil {
		fmt.Fprintln(os.Stderr, "panel: the settings file:", err)
		return
	}
	s.env.Config, s.first = c, false
}

// policy reads the file again for each request, so that a removed person is out at once.
func (s *server) policy() (*policy.File, error) {
	return policy.Current(s.config(), audit.File(s.env.Data), func(action, job string, detail any) error {
		_, err := s.log.Append("panel", action, job, detail)
		return err
	})
}

// clean removes characters that change how the text around them looks, such as those that turn
// the writing direction. Ticket text is hostile.
func clean(v any) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return '\uFFFD'
		}
		return r
	}, fmt.Sprint(v))
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("POST /login", s.enterPassword)
	mux.HandleFunc("GET /callback", s.callback)
	mux.HandleFunc("GET /enter", s.enterOnce)
	for name, kind := range map[string]string{"style.css": "text/css", "live.js": "text/javascript"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind+"; charset=utf-8")
			b, _ := embedded.ReadFile(name)
			w.Write(b)
		})
	}
	mux.HandleFunc("GET /{$}", s.as("read", s.queue))
	mux.HandleFunc("GET /job", s.as("read", s.job))
	mux.HandleFunc("GET /approvals", s.as("read", s.approvals))
	mux.HandleFunc("GET /cost", s.as("read", s.cost))
	mux.HandleFunc("GET /results", s.as("read", s.results))
	mux.HandleFunc("GET /autonomy", s.as("read", s.autonomy))
	mux.HandleFunc("GET /log", s.as("read", s.records))
	mux.HandleFunc("GET /setup", s.as("read", s.setup))
	mux.HandleFunc("GET "+firstPage, s.as("read", s.firstStart))
	mux.HandleFunc("POST "+firstPage, s.as("read", s.firstStart))
	mux.HandleFunc("GET /setup/project", s.as("read", s.projectForm))
	mux.HandleFunc("GET /setup/connection", s.as("read", s.connectionForm))
	mux.HandleFunc("POST /setup/project", s.as("read", s.projectChange)) // only the save is recorded, and it asks for configure
	mux.HandleFunc("POST /setup/connection", s.as("read", s.connectionChange))
	mux.HandleFunc("GET /setup/models", s.as("read", s.modelsForm))
	mux.HandleFunc("GET /setup/limits", s.as("read", s.limitsForm))
	mux.HandleFunc("GET /setup/ways", s.as("read", s.waysForm))
	mux.HandleFunc("POST /setup/ways", s.as("read", s.waysChange))
	mux.HandleFunc("POST /setup/models", s.as("read", s.modelsChange))
	mux.HandleFunc("POST /setup/limits", s.as("read", s.limitsChange))
	mux.HandleFunc("POST /setup/reset", s.as("read", s.reset))
	mux.HandleFunc("GET /setup/automation", s.as("read", s.automationForm))
	mux.HandleFunc("POST /setup/automation", s.as("read", s.automationChange))
	mux.HandleFunc("POST /start", s.as("start", s.startRun))
	mux.HandleFunc("POST /again", s.as("start", s.again))
	mux.HandleFunc("POST /stop", s.as("read", s.stop)) // it asks for the right to cancel itself
	mux.HandleFunc("POST /check", s.as("start", s.check))
	mux.HandleFunc("POST /setup/check", s.as("start", s.checkProject))
	mux.HandleFunc("POST /undo", s.as("start", s.draftRevert))
	mux.HandleFunc("POST /approvals", s.as("", s.answer)) // it authorizes with the requester
	mux.HandleFunc("POST /reverted", s.as("cancel", s.reverted))
	mux.HandleFunc("POST /sample", s.as("cancel", s.judge))
	mux.HandleFunc("POST /logout", s.logout)
	sameOrigin := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Host != s.public.Host {
			http.Error(w, "unknown host", http.StatusMisdirectedRequest) // a foreign name that points here
			return
		}
		// Every browser sends one of these with a form. The standard library lets requests
		// without both pass, because they come from no browser; nothing here needs that.
		if r.Method == "POST" && r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "" {
			http.Error(w, "the request does not say where it comes from", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		sameOrigin.ServeHTTP(w, r)
	})
}

// visit is one request of a person who is logged in.
type visit struct {
	w      http.ResponseWriter
	r      *http.Request
	policy *policy.File
	who    policy.Person
	recs   []audit.Record
}

func (s *server) fail(w http.ResponseWriter, err error) {
	fmt.Fprintln(os.Stderr, "panel:", err)
	http.Error(w, "The factory cannot answer now. Its log says why.", http.StatusInternalServerError)
}

// say answers with one sentence and a way on.
func (s *server) say(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	s.pages.ExecuteTemplate(w, "say", map[string]any{"Text": text, "NoRole": text == noRole})
}

const noRole = "The policy file gives you no role."

// as lets a handler run when the person may do action. Refusals of changes are recorded.
func (s *server) as(action string, next func(*visit)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.reload()
		p, err := s.policy()
		if err != nil {
			s.fail(w, err)
			return
		}
		ses, ok := s.session(r)
		if ok {
			if ok, err = s.belongs(ses, p); err != nil {
				s.fail(w, err)
				return
			}
			if !ok {
				s.forget(r) // it stays ended when the old login comes back
			}
		}
		if !ok {
			if r.Method == "GET" {
				s.toLogin(w, r)
			} else {
				s.say(w, http.StatusUnauthorized, "Log in first.")
			}
			return
		}
		who, ok := p.LoginOf(ses.id)
		if s.local || ses.print != "" {
			who, ok = policy.Person{ID: ses.id, Role: "admin"}, true
		}
		if !ok {
			s.say(w, http.StatusForbidden, noRole)
			return
		}
		if job := r.PostFormValue("job"); job != "" && !validJob.MatchString(job) { // before anything is recorded
			s.say(w, http.StatusBadRequest, "This is no name of a job.")
			return
		}
		if s.fresh() && r.URL.Path != firstPage { // nothing else has anything to show
			http.Redirect(w, r, firstPage, http.StatusSeeOther)
			return
		}
		v := &visit{w: w, r: r, policy: p, who: who}
		if action != "" && !s.allowed(v, ports.AuthRequest{Action: action, Job: r.PostFormValue("job")}) {
			return
		}
		if r.Method == "GET" {
			tag := s.tag(v)
			w.Header().Set("ETag", tag)
			if r.Header.Get("If-None-Match") == tag { // the script of an open page asks every few seconds
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		if v.recs, err = s.log.Records(); err != nil {
			s.fail(w, err)
			return
		}
		next(v)
	}
}

// tag changes whenever a page may look different: with the log, the steps of a job, the run, the policy and the person.
func (s *server) tag(v *visit) string {
	var size int64
	if info, err := os.Stat(audit.File(s.env.Data)); err == nil {
		size = info.Size()
	}
	day, asked, steps := time.DateOnly, "", ""
	if v.r.URL.Path == "/job" { // it tells how old the answer of the forge is
		day, asked = "2006-01-02 15:04", fmt.Sprint(afterwards.AskedOf(s.env.Data))
		steps = trace.Stamp(s.env.Data, v.r.FormValue("key"))
	}
	doing, _ := json.Marshal([]any{control.Stopped(s.env.Data), control.Watching(s.env.Data)})
	s.mu.Lock()
	defer s.mu.Unlock()
	h := sha256.Sum256(fmt.Appendf(nil, "%q", []any{doing, size, steps, s.running, s.lastRun, s.revision, s.broken, v.policy.ID, v.who.ID, v.who.Role, asked, time.Now().UTC().Format(day)}))
	return `"` + hex.EncodeToString(h[:16]) + `"`
}

// validJob is the form of every ticket key in this program (package intake).
var validJob = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (s *server) allowed(v *visit, q ports.AuthRequest) bool {
	q.Actor, q.Role = v.who.ID, v.who.Role
	return s.decided(v, q, v.policy.Authorize(q))
}

// decided asks the company's own gate too, records the decision and tells the person.
func (s *server) decided(v *visit, q ports.AuthRequest, d ports.Decision) bool {
	if d.Allow && q.Action != "read" && slices.ContainsFunc(s.config().Feature("gates").Names(), func(n string) bool { return strings.HasPrefix(n, "exec:") }) {
		g, ok, err := ports.One[ports.Gates](ports.Env{Config: s.config()}, "gates")
		if err != nil || !ok {
			s.fail(v.w, errors.Join(errors.New("the external gate does not start"), err))
			return false
		}
		d = g.Authorize(q)
	}
	if q.Action != "read" {
		if _, err := s.log.Append(v.who.ID, "panel."+q.Action, q.Job, d); err != nil {
			s.fail(v.w, err)
			return false
		}
	}
	if !d.Allow {
		s.say(v.w, http.StatusForbidden, "Not allowed: "+clean(d.Reason)+".")
	}
	return d.Allow
}

func (s *server) startRun(v *visit) {
	if s.start == nil {
		s.say(v.w, http.StatusNotImplemented, "This panel cannot start jobs. Use the run command.")
		return
	}
	if err := control.Release(s.log, s.env.Data, v.who.ID); err != nil {
		s.fail(v.w, err)
		return
	}
	if control.Watching(s.env.Data) != nil { // it goes on by itself
		http.Redirect(v.w, v.r, "/", http.StatusSeeOther)
		return
	}
	if !s.launch(v.who) {
		s.say(v.w, http.StatusConflict, "A run is active already.")
		return
	}
	http.Redirect(v.w, v.r, "/", http.StatusSeeOther)
}

// launch starts a run for a person, and says no when one is active already.
func (s *server) launch(who policy.Person) bool {
	s.mu.Lock()
	busy := s.running
	s.running = true
	s.mu.Unlock()
	if busy {
		return false
	}
	go func() {
		err := s.start(s.life, who.ID, who.Role)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running, s.lastRun = false, "The last run ended without an error."
		if err != nil {
			s.lastRun = "The last run ended with: " + err.Error()
		}
	}()
	return true
}

// again lets the factory solve the merge conflict of a finished request, because the person who has to merge it asks.
// It is no approval of the merge, and it lets a stopped factory stay stopped.
func (s *server) again(v *visit) {
	job := v.r.PostFormValue("job")
	s.answering.Lock() // two clicks are one decision
	defer s.answering.Unlock()
	if control.Stopped(s.env.Data) != nil {
		s.say(v.w, http.StatusConflict, "The factory is stopped. Start it again first.")
		return
	}
	watching := control.Watching(s.env.Data) != nil
	if !watching && s.start == nil {
		s.say(v.w, http.StatusNotImplemented, "This panel cannot start jobs. Use the command again.")
		return
	}
	n, err := router.StartAgain(s.log, s.config(), v.who.ID, job)
	if err != nil {
		s.fail(v.w, err)
		return
	}
	if n == 0 {
		s.say(v.w, http.StatusConflict, "This job has no merge conflict that waits for you, so nothing changed.")
		return
	}
	if !watching {
		s.launch(v.who) // an active run takes it up too, or the next one does
	}
	http.Redirect(v.w, v.r, "/job?key="+url.QueryEscape(job), http.StatusSeeOther)
}

// check asks the forge about the requests of one job now.
func (s *server) check(v *visit) {
	job := v.r.PostFormValue("job")
	ctx, stop := context.WithTimeout(s.life, 30*time.Second) // it goes on when the person leaves the page
	defer stop()
	// An answer of the last seconds is good enough, however often somebody presses the button.
	err := s.look(ctx, s.current(), afterwards.Options{Job: job, Age: 10 * time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, "panel: requests:", err) // the page of the job says what the forge or the tracker refused
	}
	if errors.Is(err, afterwards.ErrBusy) {
		s.say(v.w, http.StatusServiceUnavailable, "The factory asks about the requests already. Look at the job again in a minute.")
		return
	}
	http.Redirect(v.w, v.r, "/job?key="+url.QueryEscape(job), http.StatusSeeOther)
}

func (s *server) answer(v *visit) {
	hash, answer := v.r.PostFormValue("hash"), v.r.PostFormValue("answer")
	if answer != "approve" && answer != "reject" {
		s.say(v.w, http.StatusBadRequest, "answer must be approve or reject")
		return
	}
	// One answer after the other, and each sees the one before.
	s.answering.Lock()
	defer s.answering.Unlock()
	recs, err := s.log.Records()
	if err != nil {
		s.fail(v.w, err)
		return
	}
	open := policy.Open(recs)
	i := slices.IndexFunc(open, func(w policy.Wanted) bool { return w.Hash() == hash })
	if i < 0 {
		s.say(v.w, http.StatusConflict, "This plan does not wait for an answer any more.")
		return
	}
	w := open[i]
	q := ports.AuthRequest{Actor: v.who.ID, Role: v.who.Role, Action: "approve", Job: w.Job, Requester: w.Requester, Class: w.Plan.RiskClass}
	if !s.decided(v, q, v.policy.MayApprove(w, q.Actor, q.Role)) {
		return
	}
	if _, err := s.log.Append(v.who.ID, "approval.answer", w.Job, policy.Answered{Hash: hash, Approve: answer == "approve", By: v.who.ID}); err != nil {
		s.fail(v.w, err)
		return
	}
	http.Redirect(v.w, v.r, "/job?key="+url.QueryEscape(w.Job), http.StatusSeeOther) // it says what comes next
}

func (s *server) reverted(v *visit) {
	err := autonomy.Revert(v.recs, func(action, job string, detail any) error {
		_, err := s.log.Append(v.who.ID, action, job, detail)
		return err
	}, v.r.PostFormValue("job"), false)
	if err != nil {
		s.say(v.w, http.StatusConflict, clean(err))
		return
	}
	http.Redirect(v.w, v.r, "/job?key="+url.QueryEscape(v.r.PostFormValue("job")), http.StatusSeeOther)
}

func init() {
	command.All["panel"] = command.Command{Help: "web panel: --local for you alone on this machine, or --listen 127.0.0.1:8470 --url https://factory.example.com; panel password sets the password of its login", Run: run}
}

func run(ctx context.Context, e command.Env, args []string) error {
	if len(args) > 0 && args[0] == "password" {
		return setPassword(ctx, e, args[1:], os.Stdin)
	}
	fs := flag.NewFlagSet("panel", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8470", "address to listen on")
	public := fs.String("url", "", "address in the browser, when a TLS proxy stands in front")
	local := fs.Bool("local", false, "for you alone on this machine: no login server, the program prints a link that works once")
	every := fs.Duration("every", time.Minute, "how often to look at open requests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("panel does not know %q", fs.Arg(0))
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	if *local && (*public != "" || !policy.Loopback(host)) {
		return errors.New("--local is only for this machine, so it takes no --url and listens on 127.0.0.1")
	}
	if *public == "" {
		*public = "http://" + *listen
	}
	if !policy.Loopback(host) && !strings.HasPrefix(*public, "https://") {
		return errors.New("--listen opens the panel to other machines, so --url must be the https address of the TLS proxy")
	}
	if *every <= 0 {
		return errors.New("--every must be positive")
	}
	if err := settle(&e, *local); err != nil {
		return err
	}
	if err := os.MkdirAll(e.Data, 0o700); err != nil {
		return err
	}
	s, err := newServer(ctx, e, *public, *local)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if s.door != nil {
		defer s.tell(true)
	}
	go s.background(ctx, *every)
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	if s.fresh() {
		fmt.Fprintf(os.Stderr, "panel: there is no %s yet, and the first page writes it\n", s.where())
	}
	if *local {
		fmt.Fprintf(os.Stderr, "panel: open %s/enter?word=%s\nThe link works once and lets you do everything. Start the panel again for a new one.\n", *public, s.enter)
	} else {
		fmt.Fprintln(os.Stderr, "panel:", *public)
	}
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return ctx.Err()
}

// background removes old transcripts, follows open requests and sends finished runs to OpenTelemetry.
func (s *server) background(ctx context.Context, every time.Duration) {
	told := ""
	for {
		s.reload()
		if s.fresh() { // no request to follow, and nobody said how long transcripts stay
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
				continue
			}
		}
		e := s.current()
		s.mu.Lock()
		broken := s.broken // then nobody knows for how many days they should stay
		s.mu.Unlock()
		if !broken {
			if err := trace.Sweep(s.env.Data, int(e.Config.Limit("transcript_days"))); err != nil {
				fmt.Fprintln(os.Stderr, "panel: old transcripts:", err)
			}
		}
		endpoint, _ := e.Config.Feature("audit").Settings["otlp"].(string)
		// A public forge limits how often it answers, so requests without a level of autonomy wait longer.
		text := ""
		if err := s.look(ctx, e, afterwards.Options{Age: 5 * time.Minute, Merge: true}); err != nil {
			text = err.Error()
		}
		if text != "" && text != told { // a missing token is not news every minute
			fmt.Fprintln(os.Stderr, "panel: requests:", text)
		}
		told = text
		if endpoint != "" {
			if _, err := audit.SendNew(ctx, endpoint, s.env.Data); err != nil {
				fmt.Fprintln(os.Stderr, "panel: opentelemetry:", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
