// Package web is the panel: queue, job page, approvals and cost. It is the one place where the
// factory knows who somebody is, because people log in through OIDC. The pages are plain HTML and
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

	"github.com/sortie-ai/sortie/factory/audit"
	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
	"github.com/sortie-ai/sortie/factory/gates/autonomy"
	"github.com/sortie-ai/sortie/factory/gates/policy"
	"github.com/sortie-ai/sortie/factory/ports"
)

// Packages that cannot be imported from here fill these in.
var (
	// Start handles every waiting ticket once, as the run command does. Without it the panel
	// shows no start button.
	Start func(ctx context.Context, actor, role string) error
	// Sweep is gates.Sweep.
	Sweep func(ctx context.Context, e command.Env) ([]string, error)
)

//go:embed page.html style.css live.js
var embedded embed.FS

const (
	sessionAge = 8 * time.Hour
	loginAge   = 10 * time.Minute
)

type server struct {
	env      command.Env
	log      *audit.Log
	public   *url.URL
	start    func(ctx context.Context, actor, role string) error
	pages    *template.Template
	life     context.Context // ends with the panel
	provider *oidc.Provider

	// ponytail: sessions live in memory, so a restart logs everybody out.
	answering sync.Mutex
	mu        sync.Mutex
	sessions  map[string]session
	key       []byte // signs unfinished logins
	running   bool
	lastRun   string
}

type session struct {
	id      string // value of the login claim
	issuer  string
	claim   string
	expires time.Time
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func newServer(ctx context.Context, e command.Env, public string) (*server, error) {
	if !e.Config.Feature("gates").On || !e.Config.Feature("audit").On {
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
	s := &server{env: e, log: log, public: u, start: Start, life: ctx, sessions: map[string]session{}, key: []byte(random())}
	p, err := s.policy()
	if err != nil {
		return nil, err
	}
	if p.Login.Issuer == "" {
		return nil, errors.New("the panel needs a policy file with a login (features.gates.policy)")
	}
	if s.provider, err = oidc.NewProvider(ctx, p.Login.Issuer); err != nil {
		return nil, err
	}
	s.pages, err = template.New("").Funcs(template.FuncMap{"t": clean, "when": when, "short": short, "web": func(s string) bool { return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") }, "is": func(b *bool) bool { return b != nil && *b }, "usd": func(v float64) string { return fmt.Sprintf("%.2f", v) }}).ParseFS(embedded, "page.html")
	return s, err
}

// policy reads the file again for each request, so that a removed person is out at once.
func (s *server) policy() (*policy.File, error) {
	return policy.Current(s.env.Config, audit.File(s.env.Data), func(action, job string, detail any) error {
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
	mux.HandleFunc("GET /callback", s.callback)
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
	mux.HandleFunc("GET /autonomy", s.as("read", s.autonomy))
	mux.HandleFunc("GET /log", s.as("read", s.records))
	mux.HandleFunc("GET /setup", s.as("read", s.setup))
	mux.HandleFunc("POST /start", s.as("start", s.startRun))
	mux.HandleFunc("POST /approvals", s.as("", s.answer)) // it authorizes with the requester
	mux.HandleFunc("POST /reverted", s.as("cancel", s.reverted))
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
		p, err := s.policy()
		if err != nil {
			s.fail(w, err)
			return
		}
		ses, ok := s.session(r)
		if !ok || ses.issuer != p.Login.Issuer || ses.claim != p.Login.Claim { // the policy file may name another provider or claim since
			if r.Method == "GET" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				s.say(w, http.StatusUnauthorized, "Log in first.")
			}
			return
		}
		who, ok := p.LoginOf(ses.id)
		if !ok {
			s.say(w, http.StatusForbidden, noRole)
			return
		}
		if job := r.PostFormValue("job"); job != "" && !validJob.MatchString(job) { // before anything is recorded
			s.say(w, http.StatusBadRequest, "This is no name of a job.")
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

// tag changes whenever a page may look different: with the log, the run, the policy and the person.
func (s *server) tag(v *visit) string {
	var size int64
	if info, err := os.Stat(audit.File(s.env.Data)); err == nil {
		size = info.Size()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := sha256.Sum256(fmt.Appendf(nil, "%q", []any{size, s.running, s.lastRun, v.policy.ID, v.who.ID, v.who.Role, time.Now().UTC().Format(time.DateOnly)}))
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
	if d.Allow && q.Action != "read" && slices.ContainsFunc(s.env.Config.Feature("gates").Names(), func(n string) bool { return strings.HasPrefix(n, "exec:") }) {
		g, ok, err := ports.One[ports.Gates](ports.Env{Config: s.env.Config}, "gates")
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
	s.mu.Lock()
	busy := s.running
	s.running = true
	s.mu.Unlock()
	if busy {
		s.say(v.w, http.StatusConflict, "A run is active already.")
		return
	}
	go func() {
		err := s.start(s.life, v.who.ID, v.who.Role)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running, s.lastRun = false, "The last run ended without an error."
		if err != nil {
			s.lastRun = "The last run ended with: " + err.Error()
		}
	}()
	http.Redirect(v.w, v.r, "/", http.StatusSeeOther)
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
	command.All["panel"] = command.Command{Help: "web panel: --listen 127.0.0.1:8470 --url https://factory.example.com", Run: run}
}

func run(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("panel", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8470", "address to listen on")
	public := fs.String("url", "", "address in the browser, when a TLS proxy stands in front")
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
	if *public == "" {
		*public = "http://" + *listen
	}
	if !policy.Loopback(host) && !strings.HasPrefix(*public, "https://") {
		return errors.New("--listen opens the panel to other machines, so --url must be the https address of the TLS proxy")
	}
	if *every <= 0 {
		return errors.New("--every must be positive")
	}
	if err := os.MkdirAll(e.Data, 0o700); err != nil {
		return err
	}
	s, err := newServer(ctx, e, *public)
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	go s.background(ctx, *every)
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	fmt.Fprintln(os.Stderr, "panel:", *public)
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return ctx.Err()
}

// background follows open requests and sends finished runs to OpenTelemetry.
func (s *server) background(ctx context.Context, every time.Duration) {
	endpoint, _ := s.env.Config.Feature("audit").Settings["otlp"].(string)
	for {
		if Sweep != nil && slices.ContainsFunc(s.env.Config.Routes, watched) {
			if _, err := Sweep(ctx, s.env); err != nil {
				fmt.Fprintln(os.Stderr, "panel: autonomy:", err)
			}
		}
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

// watched reports whether a route has a level at which requests are followed.
func watched(r config.Route) bool {
	b, _ := json.Marshal(r.Autonomy)
	return strings.Contains(string(b), `"shadow"`) || strings.Contains(string(b), `"auto"`)
}
