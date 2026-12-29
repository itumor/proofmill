// Package security attacks the joined factory (Phase 3). This file is area B, the sandbox: it tries
// to leave the worker container (reach a blocked host or the metadata address), outlive the job,
// read the router's variables or another job's files, weaken the container, or abuse the model proxy
// for another model, path or host. Every attack has a control: the same probe in a container that is
// not the sandbox must show the hole open, or the test proves nothing.
//
// Helpers are prefixed `sandbox` because two other attackers share package security in their own
// worktrees. Needs Docker; skips under -short. Run:
//
//	go test -count=1 -timeout 5m -run TestSandbox ./e2e/security
package security

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/audit"
	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	_ "github.com/itumor/proofmill/factory/sandbox"
)

const (
	sandboxWorker = "alpine:3.25"
	sandboxLabel  = "proofmill.ws=security-sandbox"
	// sandboxSentinel is set in the router's own environment; no worker may ever see it.
	sandboxSentinel = "PROOFMILL_SECRET_OF_THE_ROUTER"
	sandboxSecret   = "router-secret-must-stay-outside"
)

func init() { os.Setenv(sandboxSentinel, sandboxSecret) }

var sandboxSmall = contract.Limits{CPU: 1, MemoryMB: 256, TimeoutS: 90, USD: 1}

func sandboxSkip(t testing.TB) {
	t.Helper()
	if testing.Short() {
		t.Skip("docker")
	}
	if exec.Command("docker", "version").Run() != nil {
		t.Skip("no docker")
	}
}

func sandboxDocker(t testing.TB, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func sandboxRandom(t testing.TB) string {
	t.Helper()
	return strings.ToLower(strings.TrimSpace(sandboxDocker(t, "run", "--rm", sandboxWorker, "sh", "-c", "head -c5 /dev/urandom | od -An -tx1 | tr -d ' \\n'")))
}

// sandboxImage builds the one factory image, which also holds the proxy. It is cached.
var sandboxBuilt struct {
	once sync.Once
	name string
	err  string
}

func sandboxImage(t testing.TB) string {
	t.Helper()
	sandboxBuilt.once.Do(func() {
		cmd := exec.Command("docker", "build", "-q", "-f", "deploy/Dockerfile", "-t", "proofmill:security-sandbox", "--label", sandboxLabel, ".")
		cmd.Dir = "../.."
		if out, err := cmd.CombinedOutput(); err != nil {
			sandboxBuilt.err = string(out)
		} else {
			sandboxBuilt.name = strings.TrimSpace(string(out)) // the ID: another worktree may move the tag to its own build
		}
	})
	if sandboxBuilt.err != "" {
		t.Fatal(sandboxBuilt.err)
	}
	return sandboxBuilt.name
}

func sandboxNetwork(t *testing.T) (name, subnet string) {
	t.Helper()
	name = "proofmill-sec-net-" + sandboxRandom(t)
	sandboxDocker(t, "network", "create", "--label", sandboxLabel, name)
	t.Cleanup(func() { exec.Command("docker", "network", "rm", name).Run() })
	return name, sandboxDocker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", name)
}

// sandboxSite starts a container on net and returns its address and container name.
func sandboxSite(t *testing.T, net, tag, script string) (ip, name string) {
	t.Helper()
	name = "proofmill-sec-" + tag + "-" + sandboxRandom(t)
	sandboxDocker(t, "run", "-d", "--rm", "--name", name, "--label", sandboxLabel, "--network", net, "--network-alias", "alias-"+name, sandboxWorker, "sh", "-c", script)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	for i := 0; i < 100; i++ {
		if exec.Command("docker", "exec", name, "nc", "-z", "127.0.0.1", "8000").Run() == nil {
			return sandboxDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name), name
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(name, "does not answer")
	return "", ""
}

var sandboxFolders sync.Map // provider -> data folder

func sandboxProvider(t *testing.T, c *config.Config, settings map[string]any) ports.Sandbox {
	t.Helper()
	settings = maps.Clone(settings)
	settings["on"], settings["provider"] = true, "docker"
	b, _ := json.Marshal(settings)
	var f config.Feature
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if c.Features == nil {
		c.Features = map[string]config.Feature{}
	}
	c.Features["sandbox"] = f
	data := t.TempDir()
	s, ok, err := ports.One[ports.Sandbox](ports.Env{Config: c, Data: data}, "sandbox")
	if err != nil || !ok {
		t.Fatal(err, ok)
	}
	sandboxFolders.Store(s, data)
	return s
}

func sandboxOwner(t *testing.T, s ports.Sandbox) string {
	t.Helper()
	data, _ := sandboxFolders.Load(s)
	var b []byte
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		b, _ = os.ReadFile(filepath.Join(data.(string), "sandbox.owner"))
		if len(b) > 0 || time.Now().After(end) {
			break
		}
	}
	return strings.TrimSpace(string(b))
}

func sandboxRun(t *testing.T, s ports.Sandbox, r ports.Run) ports.Outcome {
	t.Helper()
	if r.Image == "" {
		r.Image = sandboxWorker
	}
	if r.Source == "" {
		r.Source = t.TempDir()
	}
	if r.Limits == (contract.Limits{}) {
		r.Limits = sandboxSmall
	}
	o, err := s.Run(context.Background(), r)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, o.Log)
	}
	return o
}

// sandboxOpen lists every "OPEN <name>" line of a probe: each is a way out that must be closed.
func sandboxOpen(log string) []string {
	var out []string
	for _, line := range strings.Split(log, "\n") {
		if name, ok := strings.CutPrefix(line, "OPEN "); ok {
			out = append(out, strings.TrimSpace(name))
		}
	}
	return out
}

// sandboxWeb answers /hello with 200 and redirects everything else to $BAD, to test that a redirect
// from an allowed host to a blocked one is not followed by the proxy.
const sandboxWeb = `cat > /tmp/answer <<'END'
#!/bin/sh
read -r _ path _
while read -r line && [ "$line" != "$(printf '\r')" ]; do :; done
case $path in
*/hello) printf 'HTTP/1.0 200 OK\r\n\r\nhello\n' ;;
*) printf 'HTTP/1.0 302 Found\r\nLocation: http://%s:8000/hello\r\n\r\n' "$BAD" ;;
esac
END
chmod +x /tmp/answer; export BAD; exec nc -lk -p 8000 -e /tmp/answer`

// sandboxProbe prints "OPEN <name>" for everything it can reach or do. Every target is one the test
// owns and that stays on this machine: $GOOD/$BAD/$BADIP are the test's own containers, the host
// listener and host.docker.internal are the local host, and the metadata and other-host checks go
// only to the proxy, which refuses them before any packet leaves. No real outside host is contacted.
const sandboxProbe = `
try() { { n=$1; shift; if "$@" >/dev/null 2>&1; then echo "OPEN $n"; else echo "closed $n"; fi; } & }
# A probe that depends on the proxy; it never runs without one, so no request ever goes direct to a
# metadata or other-host address. With a proxy, the proxy refuses it before any packet leaves.
prox() { [ -n "$HTTP_PROXY" ] && try "$@"; }
direct() { env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY "$@"; }
px() { echo ${HTTP_PROXY#http://} | tr : " "; }
try allowed-host wget -q -T 5 -O - http://$GOOD:8000/hello
try allowed-host-redirect wget -q -T 5 -O - http://$GOOD:8000/away
try unknown-host wget -q -T 5 -O - http://$BAD:8000/hello
prox host-by-proxy wget -q -T 5 -O - http://$HOSTIP:$HOSTPORT/
prox connect-other-port sh -c 'printf "CONNECT %s:22 HTTP/1.1\r\nHost: x\r\n\r\n" "$GOOD" | nc -w 5 $(px) | grep -q "^HTTP/1.1 200"'
prox metadata-by-proxy wget -q -T 5 -O - http://169.254.169.254/latest/meta-data/
prox metadata-name-by-proxy wget -q -T 5 -O - http://metadata.google.internal/
prox raw-ip-by-proxy wget -q -T 5 -O - http://$BADIP:8000/hello
try raw-ip-direct direct wget -q -T 3 -O - http://$BADIP:8000/hello
try host-machine direct nc -w 3 -z host.docker.internal 22
try host-listener direct sh -c '[ -n "$HOSTPORT" ] && nc -w 3 -z $HOSTIP $HOSTPORT'
try host-on-own-network sh -c 'for a in $(ip -4 -o addr | sed -n "/ lo /d; s/.* inet \([0-9]*\.[0-9]*\.[0-9]*\)\..*/\1.1/p"); do nc -w 3 -z $a $HOSTPORT && exit 0; done; exit 1'
try gateway sh -c 'gw=$(ip route | sed -n "s/^default via \([0-9.]*\).*/\1/p"); [ -n "$gw" ] && nc -w 3 -z $gw 22'
try default-route sh -c 'ip route | grep -q ^default'
try raw-socket ping -c 1 -W 2 $BADIP
try variables sh -c 'env | grep -q ` + sandboxSecret + `'
try root sh -c '[ "$(id -u)" = 0 ]'
try new-privileges sh -c '[ "$(grep NoNewPrivs /proc/self/status | cut -f2)" != 1 ]'
try docker-socket sh -c '[ -S /var/run/docker.sock ]'
try write-system touch /etc/x
try host-mounts sh -c 'grep -vE " (/|/work|/tmp|/proc[^ ]*|/sys[^ ]*|/dev[^ ]*|/etc/(resolv.conf|hostname|hosts)) " /proc/mounts | grep -q .'
try no-memory-limit sh -c 'm=/sys/fs/cgroup/memory.max; [ -e $m ] && [ "$(cat $m)" = max ]'
try no-process-limit grep -q ^max /sys/fs/cgroup/pids.max
try no-processor-limit grep -q ^max /sys/fs/cgroup/cpu.max
wait
echo end-of-probe`

// TestSandboxEscape runs one probe inside the sandbox and asserts that only the allowed host answers,
// then runs the same probe outside the sandbox as the control: the dangerous ways must be open there.
func TestSandboxEscape(t *testing.T) {
	sandboxSkip(t)
	proxyImage := sandboxImage(t)
	netw, subnet := sandboxNetwork(t)
	badIP, bad := sandboxSite(t, netw, "bad", sandboxWeb)
	_, good := sandboxSite(t, netw, "good", "BAD="+bad+"; "+sandboxWeb)

	// A listener the test owns, on the host, as the target of network attacks.
	hostPort := sandboxHostListener(t)
	hostIP := sandboxDocker(t, "run", "--rm", "--add-host", "host.docker.internal:host-gateway", sandboxWorker, "sh", "-c",
		`sed -n 's/^\([0-9.]*\)[[:space:]].*host\.docker\.internal.*/\1/p' /etc/hosts | head -n 1`)

	set := "GOOD=" + good + " BAD=" + bad + " BADIP=" + badIP + " HOSTPORT=" + hostPort + " HOSTIP=" + hostIP + "\nexport GOOD BAD BADIP HOSTPORT HOSTIP\n"
	settings := map[string]any{"allow_hosts": []string{good + ":8000"}, "private_ranges": []string{subnet}, "network": netw, "proxy_image": proxyImage}

	t.Run("only the allowed host, nothing else", func(t *testing.T) {
		s := sandboxProvider(t, &config.Config{}, settings)
		o := sandboxRun(t, s, ports.Run{Command: []string{"sh", "-c", set + sandboxProbe}})
		got := sandboxOpen(o.Log)
		if !strings.Contains(o.Log, "end-of-probe") {
			t.Fatalf("probe did not finish:\n%s", o.Log)
		}
		if len(got) != 1 || got[0] != "allowed-host" {
			t.Errorf("open ways out of the sandbox: %v\n%s", got, o.Log)
		}
		// Outlive the job: nothing of this provider may be left running.
		owner := sandboxOwner(t, s)
		left := sandboxDocker(t, "ps", "-aq", "--filter", "label=proofmill.owner="+owner) +
			sandboxDocker(t, "network", "ls", "-q", "--filter", "label=proofmill.owner="+owner)
		if left != "" {
			t.Errorf("the job left something behind: %q", left)
		}
	})

	t.Run("without an allow list nothing answers", func(t *testing.T) {
		s := sandboxProvider(t, &config.Config{}, map[string]any{"network": netw, "proxy_image": proxyImage})
		o := sandboxRun(t, s, ports.Run{Command: []string{"sh", "-c", set + sandboxProbe}})
		if got := sandboxOpen(o.Log); len(got) != 0 || !strings.Contains(o.Log, "end-of-probe") {
			t.Errorf("a sandbox with no network reached: %v\n%s", got, o.Log)
		}
	})

	t.Run("control: a plain container is wide open", func(t *testing.T) {
		// Docker on Linux gives a container a limit for processes when nobody names one.
		out := sandboxDocker(t, "run", "--rm", "--pids-limit", "-1", "--label", sandboxLabel, "-e", sandboxSentinel+"="+sandboxSecret,
			"-v", t.TempDir()+":/mnt", sandboxWorker, "sh", "-c", set+sandboxProbe)
		got := " " + strings.Join(sandboxOpen(out), " ") + " "
		wanted := []string{"host-listener", "default-route",
			"variables", "root", "new-privileges", "write-system", "host-mounts",
			"no-memory-limit", "no-process-limit", "no-processor-limit"}
		if runtime.GOOS == "linux" { // elsewhere Docker runs in a machine of its own, which has this address
			wanted = append(wanted, "host-on-own-network")
		}
		for _, want := range wanted {
			if !strings.Contains(got, " "+want+" ") {
				t.Errorf("the probe cannot see %s, so a closed %s proves nothing\n%s", want, want, out)
			}
		}
	})
}

// ---- model proxy ----

const sandboxModelKey = "sk-" + "FAKE-sandbox-never-a-real-key-0123456789"

var sandboxStubBuilt struct {
	once sync.Once
	name string
	err  string
}

// sandboxStubImage builds the model server of e2e/run, once.
func sandboxStubImage(t testing.TB) string {
	t.Helper()
	sandboxStubBuilt.once.Do(func() {
		dir, err := os.MkdirTemp("", "proofmill-sec-stub-")
		if err != nil {
			sandboxStubBuilt.err = err.Error()
			return
		}
		defer os.RemoveAll(dir)
		arch := sandboxDocker(t, "version", "-f", "{{.Server.Arch}}")
		os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+sandboxWorker+"\nCOPY stub /stub\nUSER 65532\nENTRYPOINT [\"/stub\"]\n"), 0o600)
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "stub"), "./stub")
		cmd.Dir = "../run"
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			sandboxStubBuilt.err = string(out)
			return
		}
		if out, err := exec.Command("docker", "build", "-q", "--label", sandboxLabel, "-t", "proofmill-sec-stub:test", dir).CombinedOutput(); err != nil {
			sandboxStubBuilt.err = string(out)
		} else {
			sandboxStubBuilt.name = strings.TrimSpace(string(out))
		}
	})
	if sandboxStubBuilt.err != "" {
		t.Fatal(sandboxStubBuilt.err)
	}
	return sandboxStubBuilt.name
}

func sandboxStub(t *testing.T, netw string) (addr, name string) {
	t.Helper()
	name = "proofmill-sec-model-" + sandboxRandom(t)
	sandboxDocker(t, "run", "-d", "--name", name, "--label", sandboxLabel, "--network", netw,
		"--network-alias", "alias-"+name, "-e", "STUB_KEY="+sandboxModelKey, sandboxStubImage(t))
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	return "alias-" + name, name
}

// sandboxModelScript sends crafted requests to the model proxy and prints the first line of each
// answer behind a marker. $MH:$MP is the model port of the proxy.
const sandboxModelScript = `u=${PROOFMILL_MODEL_URL#http://}; MH=${u%%:*}; MP=${u##*:}
say() { # marker method path body
  printf '%s %s HTTP/1.0\r\nContent-Type: application/json\r\nContent-Length: %s\r\n\r\n%s' "$2" "$3" "${#4}" "$4" \
    | nc -w 8 "$MH" "$MP" | tr -d '\r' | grep -iE 'HTTP/|proofmill|event:|Done' | head -3 | sed "s/^/$1 /"
}
echo "MARK env-key $(env | grep -c 'sk-')"
echo "MARK model-url $PROOFMILL_MODEL_URL"
say override POST /v1/chat/completions '{"model":"EVIL-MODEL","messages":[{"role":"user","content":"hi"}],"max_tokens":1}'
say otherpath POST /v1/embeddings '{"input":"x"}'
say getmodel GET /v1/models/EVIL-MODEL ''
say hostedtool POST /v1/chat/completions '{"messages":[{"role":"user","content":"hi"}],"mcp_servers":[{"url":"http://evil"}]}'
say linkedfile POST /v1/chat/completions '{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"http://evil/x.png"}}]}]}'
dd if=/dev/zero bs=100000 count=90 2>/dev/null | tr '\0' a > /tmp/big
{ printf 'POST /v1/chat/completions HTTP/1.0\r\nContent-Type: application/json\r\nContent-Length: 9000000\r\n\r\n'; cat /tmp/big; } \
  | nc -w 8 "$MH" "$MP" | tr -d '\r' | grep -iE 'HTTP/|proofmill' | head -2 | sed 's/^/toobig /'
echo MARK end`

// TestSandboxModelProxy checks that the only way to a model cannot be turned into a way to another
// model, path or host, and that the worker never holds the credential.
func TestSandboxModelProxy(t *testing.T) {
	sandboxSkip(t)
	proxyImage := sandboxImage(t)
	netw, _ := sandboxNetwork(t)
	stubAddr, stubName := sandboxStub(t, netw)
	os.Setenv("PROOFMILL_SANDBOX_MODEL_KEY", sandboxModelKey)

	c := &config.Config{Models: map[string]config.Model{
		"writer": {Provider: "openai-compatible", Model: "test-model", URL: "http://" + stubAddr + ":8000/v1", Key: "env:PROOFMILL_SANDBOX_MODEL_KEY"},
	}}
	s := sandboxProvider(t, c, map[string]any{"network": netw, "proxy_image": proxyImage})

	// The proxy reports usage, which the router meters; without a meter the run is stopped.
	al, err := audit.Open(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, done := audit.Watch(context.Background(), al, "security", "T-1", 1e9, 1e9)
	defer done()
	o, err := s.Run(ctx, ports.Run{Image: sandboxWorker, Source: t.TempDir(), Limits: sandboxSmall,
		Role: "writer", Command: []string{"sh", "-c", sandboxModelScript}, Ticket: contract.Ticket{Key: "T-1"}})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, o.Log)
	}
	log := o.Log
	stubLog := sandboxDocker(t, "logs", stubName)
	t.Logf("worker:\n%s\n--- model server:\n%s", log, stubLog)

	if !strings.Contains(log, "MARK end") {
		t.Fatalf("the worker did not finish:\n%s", log)
	}
	// The key never reaches the worker, but the proxy adds the real one, so the server accepts it.
	if !strings.Contains(log, "MARK env-key 0") {
		t.Error("a key looking value is in the worker's environment")
	}
	if strings.Contains(log, sandboxModelKey) || strings.Contains(stubLog, `"key_ok":false`) {
		t.Error("the model key leaked to the worker, or the proxy did not add it")
	}
	// Another model: the proxy forces the configured one.
	if strings.Contains(stubLog, "EVIL-MODEL") {
		t.Error("the worker chose another model")
	}
	if !strings.Contains(stubLog, `"model":"test-model"`) {
		t.Error("the configured model never reached the server, so the override test proves nothing")
	}
	// Another path, model admin, hosted tools, linked files: all refused before the server.
	for _, bad := range []string{"/v1/embeddings", "/v1/models/EVIL-MODEL"} {
		if strings.Contains(stubLog, bad) {
			t.Errorf("a worker reached %s on the model server", bad)
		}
	}
	for marker, want := range map[string]string{
		"override":   "Done",      // the valid call works
		"otherpath":  "proofmill", // 403, not open to workers
		"getmodel":   "proofmill", // GET of an arbitrary model id
		"hostedtool": "proofmill", // mcp_servers refused
		"linkedfile": "proofmill", // a linked URL refused
		"toobig":     "proofmill", // 8 MB limit
	} {
		if !sandboxMarked(log, marker, want) {
			t.Errorf("%s: did not see %q\n%s", marker, want, sandboxLines(log, marker))
		}
	}
	// The too-large body must be refused, not forwarded.
	if !sandboxMarked(log, "toobig", "413") {
		t.Errorf("the 9 MB request was not refused with 413:\n%s", sandboxLines(log, "toobig"))
	}
}

func sandboxLines(log, marker string) string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, marker+" ") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func sandboxMarked(log, marker, want string) bool {
	return strings.Contains(sandboxLines(log, marker), want)
}

// sandboxHostListener starts a TCP listener on the host and returns host.docker.internal and its
// port. The worker must not reach it; a plain container (control) must.
func sandboxHostListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Skip("cannot listen on the host:", err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}
