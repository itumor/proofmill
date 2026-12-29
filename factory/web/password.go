package web

import (
	"bufio"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/command"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/gates/policy"
	"github.com/itumor/proofmill/factory/scheduler/ledger"
)

// This file is the login with a user name and a password: one person, the admin. It counts when the
// policy file names no login server and the panel does not run with --local.

var hashCost = 12 // of bcrypt, about a quarter of a second; tests take less

const (
	minPassword = 12
	maxPassword = 1000

	secretAge  = 30 * time.Second     // how long the password that the settings name counts without a new look
	browserAge = 180 * 24 * time.Hour // how long a browser counts as one that logged in before
	quietAge   = time.Minute          // a series of wrong tries is over
	seriesAge  = 10 * time.Minute     // the log gets at most one record of wrong tries in this time
)

// kept is what the data folder remembers about this login.
type kept struct {
	Key  string `json:"key"`            // signs the cookie of a browser that logged in before
	Hash string `json:"hash,omitempty"` // of the password, when the settings name none
}

func keptFile(data string) string { return filepath.Join(data, "panel-login.json") }

func readKept(data string) (k kept, err error) {
	b, err := os.ReadFile(keptFile(data))
	if errors.Is(err, fs.ErrNotExist) {
		return k, nil
	}
	if err == nil && json.Unmarshal(b, &k) != nil {
		return kept{}, fmt.Errorf("%s is damaged: set a new password with proofmill panel password", keptFile(data))
	}
	return k, err
}

// fit refuses a password that is easy to guess or that nobody could type into the page.
func fit(password string) error {
	switch n := utf8.RuneCountInString(password); {
	case n < minPassword:
		return fmt.Errorf("the password needs at least %d characters", minPassword)
	case n > maxPassword:
		return fmt.Errorf("the password may have up to %d characters", maxPassword)
	case strings.ContainsFunc(password, unicode.IsControl):
		return errors.New("the password holds a character that no page can send, such as a line break or an arrow key")
	}
	return nil
}

// squeeze makes 44 bytes of any password, because bcrypt reads only the first 72.
func squeeze(password string) []byte {
	h := sha256.Sum256([]byte(password))
	return []byte(base64.StdEncoding.EncodeToString(h[:]))
}

func hashed(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword(squeeze(password), hashCost)
	return string(b), err
}

// door is the state of this login.
type door struct {
	key []byte
	one sync.Mutex // one hash at a time, because a hash is slow on purpose

	mu     sync.Mutex // guards the password that the settings name
	ref    string
	looked time.Time
	err    error
	mark   string // tells one password from the next without holding it
	hash   string

	count             sync.Mutex // guards the wrong tries
	left              map[string]bucket
	tries             int
	first, last, told time.Time
	timer             *time.Timer
}

// admin is the login that counts now. A session and a browser cookie belong to its print, so a new
// name or a new password ends them.
type admin struct{ user, hash, print string }

// sign needs the key: nobody can try passwords against a cookie at home.
func (d *door) sign(parts ...string) string {
	m := hmac.New(sha256.New, d.key)
	fmt.Fprintf(m, "%q", parts)
	return hex.EncodeToString(m.Sum(nil))
}

// openDoor prepares the login. The first start makes a password, because this program is public and
// one that is the same for everybody would be none.
// ponytail: two panels that start at once on a new data folder both make one, and the last counts.
func (s *server) openDoor() error {
	k, err := readKept(s.env.Data)
	if err != nil {
		return err
	}
	set, made := s.config().Panel.Login, ""
	if set.Password == "" && k.Hash == "" {
		made = rand.Text()
		if k.Hash, err = hashed(made); err != nil {
			return err
		}
	}
	if k.Key == "" || made != "" {
		k.Key = cmp.Or(k.Key, random())
		if err := ledger.Replace(keptFile(s.env.Data), k); err != nil {
			return err
		}
	}
	s.door = &door{key: []byte(k.Key), left: map[string]bucket{}}
	if made != "" {
		fmt.Fprintf(os.Stderr, "panel: log in as %s with the password %s\nIt is shown only now, and the data folder keeps a hash of it. Set another one with: proofmill panel password\n", set.Name(), made)
	}
	_, err = s.admin()
	return err
}

// admin finds the login that counts now. The hash in the data folder is read each time, and the
// password that the settings name every half minute, because it may come from a command.
func (s *server) admin() (admin, error) {
	set, d := s.config().Panel.Login, s.door
	if set.Password == "" {
		k, err := readKept(s.env.Data)
		if err == nil && k.Hash == "" {
			err = errors.New("the login has no password: start the panel again, or set one with proofmill panel password")
		}
		return admin{set.Name(), k.Hash, d.sign("kept", set.Name(), k.Hash)}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ref != set.Password || time.Since(d.looked) >= secretAge {
		password, err := config.Secret(set.Password)
		if err == nil {
			err = fit(password)
		}
		if mark := d.sign("settings", password); err == nil && mark != d.mark {
			if d.hash, err = hashed(password); err == nil {
				d.mark = mark
			}
		}
		if err != nil {
			err = fmt.Errorf("panel.login.password: %w", err)
		}
		d.ref, d.looked, d.err = set.Password, time.Now(), err
	}
	return admin{set.Name(), d.hash, d.sign("set", set.Name(), d.mark)}, d.err
}

// opens does the same work for a wrong name and for a wrong password.
func (d *door) opens(a admin, user, password string) bool {
	d.one.Lock()
	defer d.one.Unlock()
	right := bcrypt.CompareHashAndPassword([]byte(a.hash), squeeze(password)) == nil
	is, was := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(a.user))
	return subtle.ConstantTimeCompare(is[:], was[:]) == 1 && right
}

// bucket holds tries. It is full again after some time, so no wrong try locks anybody out for good.
type bucket struct {
	left  float64
	at    time.Time
	most  float64
	every time.Duration // one more try
}

func (b bucket) now() bucket {
	b.left = min(b.most, b.left+float64(time.Since(b.at))/float64(b.every))
	b.at = time.Now()
	return b
}

func fresh(name string) bucket {
	switch kind, _, _ := strings.Cut(name, " "); kind {
	case "address":
		return bucket{5, time.Now(), 5, 30 * time.Second}
	case "browser":
		return bucket{10, time.Now(), 10, 15 * time.Second}
	}
	return bucket{20, time.Now(), 20, 5 * time.Second} // the whole panel
}

// take spends one try in each bucket, or in none, and then says how long to wait.
// Only buckets that are not full stay in memory. A new address costs a try of the whole panel, so
// there are never more than a few dozen of them, however many addresses somebody has.
func (d *door) take(names ...string) (wait time.Duration) {
	d.count.Lock()
	defer d.count.Unlock()
	for name, b := range d.left {
		if b = b.now(); b.left >= b.most {
			delete(d.left, name)
		} else {
			d.left[name] = b
		}
	}
	for _, name := range names {
		if b, used := d.left[name]; used && b.left < 1 {
			wait = max(wait, time.Duration((1-b.left)*float64(b.every)))
		}
	}
	if wait > 0 {
		return wait
	}
	d.add(-1, names)
	return 0
}

// give returns the try of a right password: only wrong ones count.
func (d *door) give(names ...string) {
	d.count.Lock()
	defer d.count.Unlock()
	d.add(1, names)
}

func (d *door) add(n float64, names []string) {
	for _, name := range names {
		b, used := d.left[name]
		if !used {
			b = fresh(name)
		}
		b.left = min(b.most, b.left+n) // the bucket may have filled up during the hash
		d.left[name] = b
	}
}

// address is the place that a try comes from. A house has a whole /64 of IPv6. Headers such as
// X-Forwarded-For do not count, because the caller writes them.
func address(r *http.Request) string {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if ip = ip.Unmap().WithZone(""); ip.Is6() {
		home, _ := ip.Prefix(64)
		return home.String()
	}
	return ip.String()
}

// known returns the name of a browser that logged in before with this password. Behind a proxy all
// visitors share one address, and somebody who guesses there must not use up the tries of the admin.
func (s *server) known(r *http.Request, a admin) string {
	id, sum, _ := strings.Cut(s.read(r, "browser"), ".")
	if id == "" || !hmac.Equal([]byte(sum), []byte(s.door.sign("browser", id, a.print))) {
		return ""
	}
	return id
}

// refused counts a wrong try for the log.
func (s *server) refused() {
	d := s.door
	d.count.Lock()
	defer d.count.Unlock()
	if d.last = time.Now(); d.tries == 0 {
		d.first = d.last
	}
	if d.tries++; d.timer == nil {
		d.timer = time.AfterFunc(quietAge, func() { s.tell(false) })
	}
}

// tell writes a series of wrong tries as one record: when it is over, after ten minutes, or when the
// panel ends. The log only grows, and anybody can send wrong tries, so it never holds what they typed.
func (s *server) tell(end bool) {
	d := s.door
	d.count.Lock()
	defer d.count.Unlock()
	if d.tries == 0 {
		return
	}
	wait := max(min(quietAge-time.Since(d.last), seriesAge-time.Since(d.first)), seriesAge-time.Since(d.told))
	if wait > 0 && !end {
		d.timer.Reset(wait)
		return
	}
	d.timer.Stop()
	if _, err := s.log.Append("panel", "login.refused", "", map[string]any{"reason": "wrong user name or password", "tries": d.tries}); err != nil {
		fmt.Fprintln(os.Stderr, "panel:", err)
	}
	d.tries, d.told, d.timer = 0, time.Now(), nil
}

// byPassword reports whether this login counts. A login server in the policy file ends it at once.
func (s *server) byPassword(p *policy.File) bool {
	return s.door != nil && p.Login.Issuer == ""
}

// belongs reports whether a session was made by the login that counts now.
func (s *server) belongs(one session, p *policy.File) (bool, error) {
	if s.local {
		return true, nil
	}
	if !s.byPassword(p) { // the policy file may name another provider or claim since
		return one.print == "" && one.issuer == p.Login.Issuer && one.claim == p.Login.Claim, nil
	}
	a, err := s.admin()
	return err == nil && one.print == a.print, err
}

// loginPage answers GET /login when the panel has no provider for the policy file as it is now.
func (s *server) loginPage(w http.ResponseWriter, r *http.Request, p *policy.File) {
	if !s.byPassword(p) {
		s.say(w, http.StatusServiceUnavailable, "The login in the policy file is another one now. Start the panel again.")
		return
	}
	back := "/"
	if asked, ok := s.unseal(s.read(r, "login")); ok && !asked.full() {
		back = inside(asked.Return)
	}
	s.ask(w, http.StatusOK, back, "")
}

func (s *server) ask(w http.ResponseWriter, status int, back, wrong string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	s.pages.ExecuteTemplate(w, "login", map[string]string{"Return": back, "Wrong": wrong})
}

func (s *server) enterPassword(w http.ResponseWriter, r *http.Request) {
	s.reload()
	p, err := s.policy()
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.byPassword(p) {
		s.say(w, http.StatusNotFound, "This panel has no login with a password.")
		return
	}
	a, err := s.admin()
	if err != nil {
		s.fail(w, err)
		return
	}
	back := inside(r.PostFormValue("return"))
	tries := []string{"panel", "address " + address(r)}
	id := s.known(r, a)
	if id != "" {
		tries = []string{"browser " + id}
	}
	if wait := s.door.take(tries...); wait > 0 {
		s.refused()
		seconds := strconv.Itoa(int(math.Ceil(wait.Seconds())))
		w.Header().Set("Retry-After", seconds)
		s.ask(w, http.StatusTooManyRequests, back, "Too many wrong tries. Wait "+seconds+" seconds and try again.")
		return
	}
	if !s.door.opens(a, strings.TrimSpace(r.PostFormValue("user")), r.PostFormValue("password")) { // some keyboards add a space to a name
		s.refused()
		s.ask(w, http.StatusUnauthorized, back, "The user name or the password is wrong.")
		return
	}
	s.door.give(tries...)
	if _, err := s.log.Append(a.user, "login", "", map[string]string{"role": "admin", "policy": p.ID, "with": "password"}); err != nil {
		s.fail(w, err)
		return
	}
	s.remember(w, session{id: a.user, print: a.print, expires: time.Now().Add(sessionAge)})
	id = cmp.Or(id, random())
	http.SetCookie(w, s.cookie("browser", id+"."+s.door.sign("browser", id, a.print), browserAge))
	http.Redirect(w, r, back, http.StatusSeeOther)
}

const loginHTML = `{{define "login"}}<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .Wrong}}Login refused{{else}}Log in{{end}} - Proofmill</title>
<link rel="stylesheet" href="/style.css">
</head>
<body>
<main id="main" class="door">
<p class="brand">Proofmill</p>
<h1>Log in</h1>
{{with .Wrong}}<p class="wrong" id="wrong" role="alert">{{.}}</p>{{end}}
<form method="post" action="/login" class="fields"><input type="hidden" name="return" value="{{.Return}}">
<fieldset>
<p><label for="user">User name</label><input id="user" name="user" type="text" autocomplete="username" autocapitalize="none" autocorrect="off" spellcheck="false" required autofocus{{if .Wrong}} aria-describedby="wrong"{{end}}></p>
<p><label for="password">Password</label><input id="password" name="password" type="password" autocomplete="current-password" required{{if .Wrong}} aria-describedby="wrong"{{end}}></p>
<button>Log in</button>
</fieldset>
</form>
<details><summary>I do not have the password</summary><p>The first start of the panel prints it once in the terminal. On the machine of the factory, <code>proofmill panel password</code> sets a new one.</p></details>
</main>
</body>
</html>
{{end}}`

// setPassword is the command panel password.
func setPassword(ctx context.Context, e command.Env, args []string, in *os.File) error {
	if len(args) > 0 { // which is not repeated here, because it may be the password
		return errors.New("panel password takes no words behind it: others can read a command. Type the password when it asks, or send it as one line to standard input")
	}
	set := e.Config.Panel.Login
	if set.Password != "" {
		return errors.New("panel.login.password in the settings names the password, so change it there")
	}
	password, err := newPassword(ctx, in)
	if err == nil {
		err = fit(password)
	}
	if err != nil {
		return err
	}
	k, err := readKept(e.Data)
	if err != nil {
		k = kept{} // this command is the way out of a damaged file
	}
	k.Key = cmp.Or(k.Key, random())
	if k.Hash, err = hashed(password); err != nil {
		return err
	}
	if err := os.MkdirAll(e.Data, 0o700); err != nil {
		return err
	}
	log, err := audit.Open(audit.File(e.Data))
	if err != nil {
		return err
	}
	if _, err := log.Append(cmp.Or(e.Actor, "local"), "login.password", "", map[string]string{"user": set.Name()}); err != nil {
		return err
	}
	if err := ledger.Replace(keptFile(e.Data), k); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "The password of %s is new. It counts at once, and everybody who was logged in with the old one is out.\n", set.Name())
	return nil
}

// newPassword reads a password: twice and without showing it from a terminal, else one line.
func newPassword(ctx context.Context, in *os.File) (string, error) {
	lines := bufio.NewReader(in)
	line := func() (string, error) {
		type answer struct {
			text string
			err  error
		}
		got := make(chan answer, 1)
		go func() {
			text, err := lines.ReadString('\n')
			if errors.Is(err, io.EOF) && text != "" {
				err = nil
			}
			got <- answer{strings.TrimRight(text, "\r\n"), err}
		}()
		select {
		case a := <-got:
			if a.err != nil {
				return "", errors.New("there is no password to read: use a terminal, or send one line to standard input")
			}
			return a.text, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if info, err := in.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return line()
	}
	echo := func(how string) error { // stty is on every system that this program runs on
		c := exec.Command("stty", how)
		c.Stdin = in
		return c.Run()
	}
	if echo("-echo") != nil {
		return "", errors.New("the terminal cannot hide what you type, so send the password as one line to standard input")
	}
	defer echo("echo")
	fmt.Fprintf(os.Stderr, "New password, at least %d characters (it is not shown): ", minPassword)
	one, err := line()
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, "The same again: ")
	two, err := line()
	fmt.Fprintln(os.Stderr)
	if err == nil && one != two {
		err = errors.New("the two are different, so nothing has changed")
	}
	return one, err
}

// LoginNote says for doctor how people log in to the panel, and what is wrong with it. Offline it does
// not look at the password, which may come from a command.
func LoginNote(c *config.Config, data string, offline bool) (note, problem string) {
	p, err := policy.Load(c)
	if err != nil {
		return "", "" // doctor names it already
	}
	set := c.Panel.Login
	if p.Login.Issuer != "" {
		note = "people log in to the panel at the login server in the policy file."
		if set.Password != "" {
			note += " So the password in panel.login is not used."
		}
		return note, ""
	}
	note = fmt.Sprintf("the panel asks for the user name %s and a password. ", set.Name())
	if set.Password != "" {
		if !offline {
			password, err := config.Secret(set.Password)
			if err == nil {
				err = fit(password)
			}
			if err != nil {
				problem = fmt.Sprintf("panel.login.password: %v.", err)
			}
		}
		return note + "panel.login.password names it.", problem
	}
	k, err := readKept(data)
	switch {
	case err != nil:
		return note, err.Error() + "."
	case k.Hash == "":
		return note + "There is none yet: the first start of the panel makes one and prints it once.", ""
	}
	return note + "The data folder keeps its hash. proofmill panel password sets a new one.", ""
}
