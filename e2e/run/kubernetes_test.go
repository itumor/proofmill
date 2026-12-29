package run

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/factory/config"
	"github.com/itumor/proofmill/factory/ports"
)

// The cluster comes from cluster.sh. Its kubeconfig file is the only one that the tests know.
func kubeconfig(t testing.TB) string {
	t.Helper()
	f := os.Getenv("PROOFMILL_RUN_KUBECONFIG")
	if f == "" {
		t.Skip("set PROOFMILL_RUN_KUBECONFIG to the file from e2e/run/cluster.sh")
	}
	return f
}

func kubectl(t testing.TB, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig(t)}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// load copies images into the node, because nothing is pulled in these tests.
func load(t testing.TB, images ...string) {
	t.Helper()
	const node = "proofmill-run-control-plane"
	loading.Lock()
	defer loading.Unlock()
	arch := docker(t, "version", "-f", "{{.Server.Os}}/{{.Server.Arch}}")
	for _, name := range images {
		if loaded[name] {
			continue
		}
		cmd := exec.Command("sh", "-c", `docker save --platform "$0" "$1" | docker exec -i "$2" ctr -n k8s.io images import --snapshotter overlayfs -`, arch, name, node)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		loaded[name] = true
	}
}

func namespace(t testing.TB) string {
	t.Helper()
	ns := "proofmill-run-" + random()
	kubectl(t, "", "create", "namespace", ns)
	t.Cleanup(func() {
		exec.Command("kubectl", "--kubeconfig", kubeconfig(t), "delete", "namespace", ns, "--wait=false").Run()
	})
	return ns
}

func TestSandboxKubernetes(t *testing.T) {
	t.Parallel()
	kubeconfig(t)
	proxyImage := image(t)
	load(t, proxyImage, worker)
	ns := namespace(t)
	for name, bad := range map[string]string{"good": "bad", "bad": ""} {
		kubectl(t, "", "-n", ns, "run", name, "--image", worker, "--image-pull-policy=Never", "--port=8000", "--expose", "--env=BAD="+bad, "--command", "--", "sh", "-c", web)
	}
	kubectl(t, "", "-n", ns, "wait", "--for=condition=Ready", "pod/good", "pod/bad", "--timeout=60s")
	ip := func(name string) string {
		return kubectl(t, "", "-n", ns, "get", "pod", name, "-o", "jsonpath={.status.podIP}")
	}
	set := "GOOD=good BAD=bad GOODIP=" + ip("good") + " BADIP=" + ip("bad") + "\nexport GOOD BAD GOODIP BADIP\n"
	more := `
try cluster-api direct nc -w 3 -z $KUBERNETES_SERVICE_HOST $KUBERNETES_SERVICE_PORT
try cluster-dns sh -c 'nslookup good.` + ns + `.svc.cluster.local 10.96.0.10 | grep -A2 "^Name" | grep -q Address'
try service-account sh -c '[ -e /var/run/secrets/kubernetes.io/serviceaccount/token ]'
wait
echo end-of-probe`

	for _, runtime := range []string{"default", "gvisor"} {
		t.Run(runtime, func(t *testing.T) {
			t.Parallel()
			settings := map[string]any{"allow_hosts": []string{"good:8000"}, "private_ranges": []string{"10.244.0.0/16", "10.96.0.0/16"},
				"proxy_image": proxyImage, "namespace": ns, "kubeconfig": kubeconfig(t), "runtime": runtime}
			s := provider(t, "kubernetes", &config.Config{}, settings)
			script := set + probe + more + "\ndmesg 2>/dev/null | head -3; uname -a; mount | grep -E ' /(work|tmp) '; exit 7"
			o, err := s.Run(t.Context(), ports.Run{Image: worker, Source: t.TempDir(), Command: []string{"sh", "-c", script}, Limits: small})
			if err != nil || o.ExitCode != 7 {
				t.Fatal(err, o.ExitCode, o.Log)
			}
			answered(t, probe+more, o.Log)
			got := open(o.Log)
			// Every pod has a default route. What counts is that nothing answers through it.
			if got = slices.DeleteFunc(got, func(s string) bool { return s == "default-route" }); strings.Join(got, " ") != "allowed-host" {
				t.Errorf("open: %v\n%s", got, o.Log)
			}
			if gvisor := strings.Contains(strings.ToLower(o.Log), "gvisor"); gvisor != (runtime == "gvisor") {
				t.Errorf("runtime %s: %s", runtime, o.Log)
			}
			background(t, s)
		})
	}
	t.Run("control: an ordinary pod is open", func(t *testing.T) {
		t.Parallel()
		kubectl(t, "", "-n", ns, "run", "open", "--image", worker, "--image-pull-policy=Never", "--restart=Never",
			"--env=X=must-stay-outside", "--command", "--", "sh", "-c", set+probe+more)
		// "run -i" loses what the pod prints before the client is attached.
		kubectl(t, "", "-n", ns, "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/open", "--timeout=120s")
		out := kubectl(t, "", "-n", ns, "logs", "open")
		answered(t, probe+more, out)
		got := " " + strings.Join(open(out), " ") + " "
		for _, want := range []string{"allowed-host", "unknown-host", "raw-ip-direct", "good-ip-direct", "cluster-api", "cluster-dns", "service-account",
			"dns-embedded-unknown", "default-route", "variables", "root", "write-system", "no-memory-limit", "no-processor-limit"} {
			if !strings.Contains(got, " "+want+" ") {
				t.Errorf("the probe cannot see %s\n%s", want, out)
			}
		}
	})
	t.Run("nobody else reaches the proxy", func(t *testing.T) {
		t.Parallel()
		s := provider(t, "kubernetes", &config.Config{}, map[string]any{"allow_hosts": []string{"good:8000"}, "private_ranges": []string{"10.0.0.0/8"},
			"proxy_image": proxyImage, "namespace": ns, "kubeconfig": kubeconfig(t)})
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.Run(ctx, ports.Run{Image: worker, Source: t.TempDir(), Command: []string{"sleep", "60"}, Limits: small})
		}()
		var target string
		until(t, func() bool {
			target = kubectl(t, "", "-n", ns, "get", "pod", "-l", "proofmill.role=worker,proofmill.owner="+owner(t, s), "-o", `jsonpath={range .items[?(@.status.phase=="Running")]}{.spec.containers[0].env[?(@.name=="HTTP_PROXY")].value}{end}`)
			return target != ""
		})
		addr := strings.Replace(strings.TrimPrefix(target, "http://"), ":", " ", 1)
		if exec.Command("kubectl", "--kubeconfig", kubeconfig(t), "-n", ns, "exec", "bad", "--", "nc", "-w", "3", "-z", strings.Fields(addr)[0], strings.Fields(addr)[1]).Run() == nil {
			t.Error("another pod reaches the proxy at", addr)
		}
		stop()
		<-done
		until(t, func() bool {
			return kubectl(t, "", "-n", ns, "get", "pod,networkpolicy", "-l", "proofmill.owner="+owner(t, s), "-o", "name") == ""
		})
	})
}

// Without a policy engine the worker must not start. The guard has to fail in a pod that no policy selects.
func TestGuardFailsInAnOpenCluster(t *testing.T) {
	t.Parallel()
	kubeconfig(t)
	proxyImage := image(t)
	load(t, proxyImage)
	ns := namespace(t)
	out, err := exec.Command("kubectl", "--kubeconfig", kubeconfig(t), "-n", ns, "run", "guard", "--image", proxyImage, "--image-pull-policy=Never", "--restart=Never",
		"--rm", "-i", "--quiet", "--", "--config", "/etc/proofmill/proxy.yaml", "proxy", "guard", "3s").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "can reach other addresses") {
		t.Errorf("%v: %s", err, out)
	}
}
