package intake

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sortie-ai/sortie/factory/command"
	"github.com/sortie-ai/sortie/factory/config"
)

func init() {
	command.All["webhook"] = command.Command{Help: "receive signed ticket requests from bots", Run: serve}
}

// serve stores each request as a ticket file. The next poll finds it, so a receiver that is down
// loses nothing that the sender repeats, and nothing else depends on it.
func serve(ctx context.Context, e command.Env, args []string) error {
	fs := flag.NewFlagSet("webhook", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8099", "address; put a TLS proxy in front of any other")
	name := fs.String("connection", "", "connection of type file that receives the tickets")
	secret := fs.String("secret", "", "reference to the shared secret, for example env:PROOFMILL_WEBHOOK_SECRET")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !e.Config.Feature("intake").On {
		return errors.New("feature intake is off")
	}
	conn, ok := e.Config.Connections[*name]
	if !ok || conn.Type != "file" {
		return fmt.Errorf("--connection %q is not a connection of type file", *name)
	}
	key, err := config.Secret(*secret)
	if err != nil {
		return err
	}
	if len(key) < 16 {
		return errors.New("the webhook secret needs at least 16 characters")
	}
	dir := conn.Path
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(e.Config.Dir, dir)
	}
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	s := &http.Server{Handler: receiver{dir, []byte(key)}, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	fmt.Fprintln(os.Stderr, "listening on", l.Addr())
	if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type receiver struct {
	dir string
	key []byte
}

// ServeHTTP accepts one ticket: the fields of a ticket file as JSON, signed like a GitHub webhook
// (X-Hub-Signature-256: sha256=HMAC of the body).
func (h receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "the body is too large", http.StatusRequestEntityTooLarge)
		return
	}
	mac := hmac.New(sha256.New, h.key)
	mac.Write(body)
	if !hmac.Equal([]byte("sha256="+hex.EncodeToString(mac.Sum(nil))), []byte(r.Header.Get("X-Hub-Signature-256"))) {
		http.Error(w, "wrong signature", http.StatusUnauthorized)
		return
	}
	created, err := h.store(body)
	switch {
	case errors.Is(err, errOther):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	case created:
		w.WriteHeader(http.StatusCreated)
	default: // the same event again
		w.WriteHeader(http.StatusOK)
	}
}

var errOther = errors.New("another ticket has this key")

func (h receiver) store(body []byte) (created bool, err error) {
	var t ticketFile
	dec := yaml.NewDecoder(bytes.NewReader(body)) // JSON is YAML
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return false, err
	}
	if t.Schedule != nil {
		return false, errors.New("a webhook cannot set a schedule")
	}
	if t.Title == "" || t.Author == "" {
		return false, errors.New("title and author are needed")
	}
	if t.Key == "" { // the same content is the same event
		t.Key = fmt.Sprintf("hook-%x", sha256.Sum256(body))[:21]
	}
	if !validKey.MatchString(t.Key) {
		return false, fmt.Errorf("ticket key %q is not usable as a branch name", t.Key)
	}
	file := filepath.Join(h.dir, "webhook-"+t.Key+".yaml")
	others, err := filepath.Glob(filepath.Join(h.dir, "*.yaml"))
	if err != nil {
		return false, errors.New("cannot store the ticket")
	}
	for _, name := range others { // a bot must not take the place of a person's ticket
		if o, err := readTicket(name); err == nil && name != file && strings.EqualFold(o.Key, t.Key) {
			return false, errOther
		}
	}
	// The sender proved that it knows the secret, not that it is this person.
	t.Author = "webhook:" + t.Author
	text, err := yaml.Marshal(t)
	if err != nil {
		return false, err
	}
	// Write first and link then, so that a poll never sees half a file and the first one wins.
	tmp, err := os.CreateTemp(h.dir, ".hook-")
	if err != nil {
		return false, errors.New("cannot store the ticket")
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(text)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return false, errors.New("cannot store the ticket")
	}
	if err := os.Link(tmp.Name(), file); err == nil {
		return true, nil
	}
	old, err := os.ReadFile(file)
	if err != nil {
		return false, errors.New("cannot store the ticket")
	}
	if !bytes.Equal(old, text) {
		return false, errOther
	}
	return false, nil
}
