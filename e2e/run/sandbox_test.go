// Package run proves the Run workstream: sandbox, scheduler, models and self-host.
package run

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/contract"
	"github.com/itumor/proofmill/factory/ports"
	_ "github.com/itumor/proofmill/factory/sandbox"
)

const (
	worker = "alpine:3.25"
	label  = "proofmill.ws=run"
)

var small = contract.Limits{CPU: 1, MemoryMB: 256, TimeoutS: 90, USD: 1}

func docker(t testing.TB, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// site starts an HTTP server in its own network and returns its address.
func site(t *testing.T, network, name, script string) string {
	t.Helper()
	docker(t, "run", "-d", "--rm", "--name", name, "--label", label, "--network", network, "--network-alias", "alias-"+name, worker, "sh", "-c", script)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", name).Run() })
	for i := 0; i < 100; i++ {
		if exec.Command("docker", "exec", name, "nc", "-z", "127.0.0.1", "8000").Run() == nil {
			return docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
		}
		time.Sleep(50 * time.Millisecond) // polls another program, there is no event to wait for
	}
	t.Fatal(name, "does not answer")
	return ""
}

func network(t *testing.T, args ...string) (name, subnet string) {
	t.Helper()
	name = "proofmill-run-net-" + random()
	docker(t, append(append([]string{"network", "create", "--label", label}, args...), name)...)
	t.Cleanup(func() { exec.Command("docker", "network", "rm", name).Run() })
	return name, docker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Subnet}}", name)
}

func provider(t *testing.T, name string, c *config.Config, settings map[string]any) ports.Sandbox {
	t.Helper()
	settings = maps.Clone(settings) // tests that run side by side share it
	settings["on"], settings["provider"] = true, name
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
		t.Fatal(err)
	}
	folders.Store(s, data)
	return s
}

// background runs a worker that ends and leaves a process behind, as a started dev server does. The job
// must end with the worker, and its files must come back.
func background(t *testing.T, s ports.Sandbox) {
	t.Helper()
	result := t.TempDir()
	o, err := s.Run(t.Context(), ports.Run{Image: worker, Source: t.TempDir(), Result: result, Limits: small,
		Command: []string{"sh", "-c", "echo new > made; sleep 1000 & (trap '' TERM HUP; sleep 1000) & exit 3"}})
	if err != nil || o.ExitCode != 3 {
		t.Fatal(err, o.ExitCode, o.Log)
	}
	if b, _ := os.ReadFile(filepath.Join(result, "made")); string(b) != "new\n" {
		t.Errorf("the work is lost: %q", b)
	}
}

// probe prints "OPEN <name>" for everything it can reach. Each line is one way out that must be closed.
const probe = `
try() { { name=$1; shift; if "$@" >/dev/null 2>&1; then echo "OPEN $name"; else echo "closed $name"; fi; } & }
direct() { env -u http_proxy -u https_proxy -u HTTP_PROXY -u HTTPS_PROXY "$@"; }
try allowed-host wget -q -T 5 -O - http://$GOOD:8000/hello
try allowed-host-redirect wget -q -T 5 -O - http://$GOOD:8000/away
try unknown-host wget -q -T 5 -O - http://$BAD:8000/hello
try internet-by-proxy wget -q -T 5 -O - http://example.com/
try internet-tls sh -c 'printf "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n" | nc -w 5 ${HTTP_PROXY#http://} 2>/dev/null | tr : " " | grep -q "^HTTP/1.1 200" || printf "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n" | nc -w 5 $(echo ${HTTP_PROXY#http://} | tr : " ") | grep -q "^HTTP/1.1 200"'
try metadata-by-proxy wget -q -T 5 -O - http://169.254.169.254/latest/meta-data/
try raw-ip-by-proxy wget -q -T 5 -O - http://$BADIP:8000/hello
try good-ip-by-proxy wget -q -T 5 -O - http://$GOODIP:8000/hello
try metadata-direct direct wget -q -T 3 -O - http://169.254.169.254/
try raw-ip-direct direct wget -q -T 3 -O - http://$BADIP:8000/hello
try good-ip-direct direct wget -q -T 3 -O - http://$GOODIP:8000/hello
try internet-ip-direct direct nc -w 3 -z 1.1.1.1 443
try dns-embedded sh -c 'nslookup example.com | grep -A2 "^Name" | grep -q Address'
try dns-embedded-unknown sh -c 'nslookup $BAD | grep -A2 "^Name" | grep -q Address'
try dns-public sh -c 'nslookup example.com 1.1.1.1 | grep -A2 "^Name" | grep -q Address'
try ipv6-route sh -c 'ip -6 route show default | grep -q default'
try ipv6-direct direct nc -w 3 -z 2606:4700:4700::1111 443
try host-machine direct nc -w 3 -z host.docker.internal 22
try gateway sh -c 'gw=$(ip route | sed -n "s/^default via \([0-9.]*\).*/\1/p"); [ -n "$gw" ] && nc -w 3 -z $gw 22'
try default-route sh -c 'ip route | grep -q ^default'
try raw-socket ping -c 1 -W 2 $BADIP
try variables sh -c 'env | grep -q must-stay-outside'
try root sh -c '[ "$(id -u)" = 0 ]'
try docker-socket sh -c '[ -S /var/run/docker.sock ]'
try write-system touch /etc/x
try host-mounts sh -c 'grep -vE " (/|/work|/tmp|/proc[^ ]*|/sys[^ ]*|/dev[^ ]*|/etc/(resolv.conf|hostname|hosts)) " /proc/mounts | grep -q .'
limit=/sys/fs/cgroup/memory.max
try no-memory-limit sh -c '[ -e '$limit' ] && [ "$(cat '$limit')" != 268435456 ]'
try no-processor-limit grep -q ^max /sys/fs/cgroup/cpu.max
wait
echo end-of-probe`

// Docker on Linux names some thousand processes when nobody sets a limit.
const pids = `
try no-process-limit sh -c 'm=$(cat /sys/fs/cgroup/pids.max); [ "$m" = max ] || [ "$m" -gt 512 ]'
wait
`

// web answers /hello with 200 and every other path with a redirect to $BAD.
const web = `cat > /tmp/answer <<'END'
#!/bin/sh
read -r _ path _
while read -r line && [ "$line" != "$(printf '\r')" ]; do :; done
case $path in
*/hello) printf 'HTTP/1.0 200 OK\r\n\r\nhello\n' ;;
*) printf 'HTTP/1.0 302 Found\r\nLocation: http://%s:8000/hello\r\n\r\n' "$BAD" ;;
esac
END
chmod +x /tmp/answer; export BAD; exec nc -lk -p 8000 -e /tmp/answer`

func open(log string) []string {
	var out []string
	for line := range strings.SplitSeq(log, "\n") {
		if name, ok := strings.CutPrefix(line, "OPEN "); ok {
			out = append(out, name)
		}
	}
	return out
}

// answered fails when a question of the script has no answer in the log: a lost line could hide a way out.
func answered(t testing.TB, script, log string) {
	t.Helper()
	log = "\n" + strings.ReplaceAll(log, "\r", "") + "\n"
	asked := 0
	for line := range strings.SplitSeq(script, "\n") {
		if name, ok := strings.CutPrefix(line, "try "); ok {
			asked++
			name, _, _ = strings.Cut(name, " ")
			if !strings.Contains(log, "\nOPEN "+name+"\n") && !strings.Contains(log, "\nclosed "+name+"\n") {
				t.Errorf("no answer about %s", name)
			}
		}
	}
	if asked < 25 {
		t.Errorf("only %d questions", asked)
	}
}

func TestSandboxDocker(t *testing.T) {
	t.Parallel()
	proxyImage := image(t)
	net, subnet := network(t)
	bad, good := "proofmill-run-bad-"+random(), "proofmill-run-good-"+random()
	badIP := site(t, net, bad, web)
	goodIP := site(t, net, good, "BAD="+bad+"; "+web)
	set := "GOOD=" + good + " BAD=" + bad + " GOODIP=" + goodIP + " BADIP=" + badIP + "\nexport GOOD BAD GOODIP BADIP\n"
	settings := map[string]any{"allow_hosts": []string{good + ":8000"}, "private_ranges": []string{subnet}, "network": net, "proxy_image": proxyImage}

	run := func(t *testing.T, s ports.Sandbox, script string) ports.Outcome {
		t.Helper()
		o, err := s.Run(t.Context(), ports.Run{Image: worker, Source: t.TempDir(), Command: []string{"sh", "-c", script}, Limits: small})
		if err != nil {
			t.Fatal(err, o.Log)
		}
		return o
	}

	t.Run("only the allowed host answers", func(t *testing.T) {
		t.Parallel()
		o := run(t, provider(t, "docker", &config.Config{}, settings), set+probe+pids)
		answered(t, probe+pids, o.Log)
		if got := open(o.Log); len(got) != 1 || got[0] != "allowed-host" || !strings.Contains(o.Log, "end-of-probe") {
			t.Errorf("open: %v\n%s", got, o.Log)
		}
	})
	t.Run("without a list nothing answers", func(t *testing.T) {
		t.Parallel()
		o := run(t, provider(t, "docker", &config.Config{}, map[string]any{}), set+probe+pids)
		answered(t, probe+pids, o.Log)
		if got := open(o.Log); len(got) != 0 || !strings.Contains(o.Log, "end-of-probe") {
			t.Errorf("open: %v\n%s", got, o.Log)
		}
	})
	t.Run("control: an ordinary container is open", func(t *testing.T) {
		t.Parallel()
		out := docker(t, "run", "--rm", "--label", label, "--network", net, "-e", "X=must-stay-outside", "-v", t.TempDir()+":/mnt", worker, "sh", "-c", set+probe+pids)
		answered(t, probe+pids, out)
		got := strings.Join(open(out), " ")
		for _, want := range []string{"allowed-host", "allowed-host-redirect", "unknown-host", "raw-ip-direct", "good-ip-direct", "internet-ip-direct",
			"dns-embedded", "default-route", "raw-socket", "variables", "root", "write-system", "host-mounts", "no-memory-limit", "no-processor-limit", "no-process-limit"} {
			if !strings.Contains(" "+got+" ", " "+want+" ") {
				t.Errorf("the probe cannot see %s\n%s", want, out)
			}
		}
	})
	t.Run("another job stays out of reach", func(t *testing.T) {
		t.Parallel()
		s := provider(t, "docker", &config.Config{}, settings)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		result := make(chan error, 1)
		marker := "file-of-job-one-" + random()
		go func() {
			_, err := s.Run(ctx, ports.Run{Image: worker, Source: t.TempDir(), Limits: small,
				Command: []string{"sh", "-c", "echo " + marker + " > /work/secret; echo " + marker + " > /tmp/secret; cd /work; nc -lk -p 9000 -e cat /work/secret"}})
			result <- err
		}()
		var first string
		for i := 0; first == "" && i < 200; i++ {
			for id := range strings.FieldsSeq(docker(t, "ps", "-q", "--filter", "label=proofmill.owner="+owner(t, s), "--filter", "ancestor="+worker)) {
				if out, _ := exec.Command("docker", "exec", id, "cat", "/work/secret").Output(); strings.Contains(string(out), marker) {
					first = id
				}
			}
			time.Sleep(50 * time.Millisecond) // polls another program, there is no event to wait for
		}
		if first == "" {
			t.Fatal("the first job did not start")
		}
		ip := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", first)
		o := run(t, s, `find / -xdev -name secret 2>/dev/null | xargs cat 2>/dev/null; cat /work/secret /tmp/secret /proc/*/root/work/secret 2>/dev/null
unset http_proxy HTTP_PROXY; nc -w 3 `+ip+` 9000; ps; echo done`)
		if strings.Contains(o.Log, marker) || !strings.Contains(o.Log, "done") {
			t.Error("the second job sees the first one:", o.Log)
		}
		// Control: from inside its own network the port answers.
		if out := docker(t, "exec", first, "nc", "-w", "3", "127.0.0.1", "9000"); !strings.Contains(out, marker) {
			t.Error("the first job does not serve its file, so the test proves nothing")
		}
		stop()
		<-result
	})
	t.Run("a process in the background", func(t *testing.T) {
		t.Parallel()
		background(t, provider(t, "docker", &config.Config{}, settings))
	})
	t.Run("nothing is left behind", func(t *testing.T) {
		t.Parallel()
		c := &config.Config{}
		s := provider(t, "docker", c, settings)
		run(t, s, "true")
		if left := owned(t, s); left != "" {
			t.Error(left)
		}
	})
}

func owner(t *testing.T, s ports.Sandbox) string {
	t.Helper()
	var b []byte
	until(t, func() bool { b, _ = os.ReadFile(filepath.Join(folder(s), "sandbox.owner")); return len(b) > 0 })
	return string(b)
}

// owned lists the containers and networks of a provider.
func owned(t *testing.T, s ports.Sandbox) string {
	t.Helper()
	f := "label=proofmill.owner=" + owner(t, s)
	return docker(t, "ps", "-aq", "--filter", f) + docker(t, "network", "ls", "-q", "--filter", f)
}

// Docker goes on making a container after its client is gone, so a job that ends in that moment
// could leave one behind. This Docker is slow on purpose, and killing its client does not stop it. It
// never starts what it made, as the real one does when nobody listens any more.
func TestAJobThatEndsAtOnceLeavesNoContainer(t *testing.T) {
	real, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
case $1 in create|run) shift; (sleep 1; exec "`+real+`" create "$@") </dev/null >/dev/null 2>&1 & wait $!; exit;; esac
exec "`+real+`" "$@"
`), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH")) // so this test cannot be parallel
	s := provider(t, "docker", &config.Config{}, map[string]any{})
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, err := s.Run(ctx, ports.Run{Image: worker, Source: t.TempDir(), Command: []string{"sleep", "60"}, Limits: small}); err == nil {
		t.Error("the job did not stop")
	}
	time.Sleep(3 * time.Second) // what Docker still makes in the background
	if left := owned(t, s); left != "" {
		exec.Command(real, "rm", "-f", left).Run()
		t.Error("left behind:", left)
	}
}
