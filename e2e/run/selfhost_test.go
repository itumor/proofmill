package run

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itumor/proofmill/e2e/govern/op"
)

// The compose file starts in a network without a way out. The name server of the factory writes
// down every name that it asks for, so a call to an unknown place is seen and not only blocked.
func TestComposeWithoutInternet(t *testing.T) {
	t.Parallel()
	f := startForge(t)
	proxyImage := image(t)
	harnessImage(t, "opencode")
	net, _ := network(t, "--internal")
	docker(t, "network", "connect", net, f.name)
	t.Cleanup(func() { exec.Command("docker", "network", "disconnect", "-f", net, f.name).Run() })
	server := stub(t, net, "STUB_COMMAND="+strings.ReplaceAll(fix, "times.sh", "times1.sh"))
	address := func(name string) string {
		return docker(t, "inspect", "-f", fmt.Sprintf(`{{(index .NetworkSettings.Networks %q).IPAddress}}`, net), name)
	}
	names := "proofmill-run-names-" + random()
	docker(t, "run", "-d", "--name", names, "--label", label, "--network", net, "--user", "0", "-e", fmt.Sprintf("STUB_NAMES=%s=%s %s=%s", f.name, address(f.name), server, address(server)), stubImage(t))
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", names).Run() })

	repo := f.repo(t, 1)
	x := configured(t, f, "http://"+f.name+":3000", repo, fmt.Sprintf("network: %s, proxy_image: %q", net, proxyImage),
		"  model_choice: { on: true, prices: { test-model: { input: 1, output: 10 } } }\n",
		fmt.Sprintf("models:\n  writer: { harness: opencode, provider: openai-compatible, model: test-model, url: \"http://%s:8000/v1\", key: %s }\n", server, "env:PROOFMILL_FAKE_MODEL_KEY"))
	x.ticket(t, 1, ticket(1, "wrong result"))
	for name, text := range map[string]string{
		".env":        "PROOFMILL_E2E_GITEA=" + f.token + "\nPROOFMILL_FAKE_MODEL_KEY=" + fakeKey + "\n",
		"resolv.conf": "nameserver " + address(names) + "\n",
		"test.yaml": `services:
  factory:
    volumes: ["./resolv.conf:/etc/resolv.conf:ro"]
    labels: ["` + label + `"]
networks:
  factory: { external: true }
`,
	} {
		if err := os.WriteFile(filepath.Join(x.dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The user of the container is not the owner of this folder.
	if out, err := exec.Command("chmod", "-R", "a+rX", x.dir).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	project := "proofmill-run-" + random()
	compose := func(args ...string) string {
		cmd := exec.Command("docker", append([]string{"compose", "-p", project, "--project-directory", x.dir, "-f", "../../deploy/compose.yaml", "-f", filepath.Join(x.dir, "test.yaml")}, args...)...)
		cmd.Env = append(os.Environ(), "PROOFMILL_IMAGE="+proxyImage, "PROOFMILL_NETWORK="+net, "PROOFMILL_POLL_SECONDS=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("compose %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { compose("down", "-v") })
	compose("up", "-d")
	until(t, func() bool {
		if _, pulls := f.seen(t, repo); len(pulls) == 1 {
			return true
		}
		if log := compose("logs", "factory"); strings.Contains(log, `"state":"failed"`) || strings.Contains(log, "proofmill: ") {
			t.Fatal(log)
		}
		return false
	})
	if got := f.file(t, repo, "proofmill/T-1", program(1)); !strings.Contains(got, "$1 * $2") {
		t.Errorf("branch holds %q", got)
	}

	asked := func() (out []string) {
		for _, line := range strings.Split(docker(t, "logs", names), "\n") {
			if name, ok := strings.CutPrefix(line, "asked: "); ok && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
		return out
	}
	if got := asked(); len(got) != 1 || got[0] != f.name {
		t.Errorf("the factory asked for %v, want only %s", got, f.name)
	}
	// Control: a call to the outside is blocked, and the name server sees it.
	if exec.Command("docker", "compose", "-p", project, "exec", "-T", "factory", "wget", "-T", "3", "-O", "/dev/null", "http://outside.example.com").Run() == nil {
		t.Error("control: the internet is not blocked")
	}
	if !slices.Contains(asked(), "outside.example.com") {
		t.Error("control: the name server did not see the call")
	}
	if exec.Command("docker", "compose", "-p", project, "exec", "-T", "factory", "nc", "-w", "3", "-z", "1.1.1.1", "443").Run() == nil {
		t.Error("control: a raw address outside answers")
	}
}

// The chart in a cluster, in a namespace with the strictest pod rules.
func TestChart(t *testing.T) {
	t.Parallel()
	config := kubeconfig(t)
	proxyImage, harness := image(t), harnessImage(t, "opencode")
	ns, outer := namespace(t), namespace(t) // the factory, and the servers that it talks to
	docker(t, "image", "inspect", giteaImage)
	load(t, proxyImage, harness, stubImage(t), giteaImage)
	kubectl(t, "", "label", "namespace", ns, "pod-security.kubernetes.io/enforce=restricted")

	run := func(name, img, port string, env ...string) {
		args := []string{"-n", outer, "run", name, "--image", img, "--image-pull-policy=Never", "--port=" + port, "--expose"}
		for _, e := range env {
			args = append(args, "--env="+e)
		}
		kubectl(t, "", args...)
	}
	run("gitea", giteaImage, "3000", "GITEA__security__INSTALL_LOCK=true", "GITEA__database__DB_TYPE=sqlite3", "GITEA__server__OFFLINE_MODE=true",
		"GITEA__server__ROOT_URL=http://gitea."+outer+":3000/")
	run("model", stubImage(t), "8000", "STUB_KEY="+fakeKey, "STUB_COMMAND="+repair)
	kubectl(t, "", "-n", outer, "wait", "--for=condition=Ready", "pod/gitea", "pod/model", "--timeout=90s")
	until(t, func() bool { // a forwarded port breaks when nobody listens yet
		return exec.Command("kubectl", "--kubeconfig", config, "-n", outer, "exec", "gitea", "--", "wget", "-qO", "/dev/null", "http://127.0.0.1:3000/api/healthz").Run() == nil
	})
	f := &forge{url: forward(t, config, outer, "pod/gitea", "3000")}
	f.prepare(t, func(args ...string) string {
		return kubectl(t, "", append([]string{"-n", outer, "exec", "gitea", "--"}, args...)...)
	})
	repo := f.repo(t, 2)

	kubectl(t, "", "-n", ns, "create", "secret", "generic", "keys", "--from-literal=PROOFMILL_E2E_GITEA="+f.token, "--from-literal=PROOFMILL_FAKE_MODEL_KEY="+fakeKey)
	kubectl(t, "", "-n", ns, "create", "configmap", "tickets", "--from-literal=1.yaml="+ticket(1, "wrong result"))
	values := filepath.Join(t.TempDir(), "values.yaml")
	os.WriteFile(values, []byte(fmt.Sprintf(`image: %s
pullPolicy: Never
schedule: "0 0 1 1 *"
secretName: keys
volumes: [{ name: tickets, configMap: { name: tickets } }]
volumeMounts: [{ name: tickets, mountPath: /tickets }]
config:
  version: 1
  connections:
    tickets: { type: file, path: /tickets }
    forge: { type: gitea, url: "http://gitea.%s:3000", token: %s }
  routes:
    - from: { connection: tickets, labels: [factory] }
      to: { connection: forge, repos: [factory/%s] }
  models:
    writer: { harness: opencode, provider: openai-compatible, model: test-model, url: "http://model.%s:8000/v1", key: %s }
  features:
    model_choice: { on: true, prices: { test-model: { input: 1, output: 10 } } }
`, proxyImage, outer, "env:PROOFMILL_E2E_GITEA", repo, outer, "env:PROOFMILL_FAKE_MODEL_KEY")), 0o600)
	helm := func(args ...string) string {
		cmd := exec.Command("helm", append(args, "--kubeconfig", config, "--namespace", ns)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()} // no repository or login of this user
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("helm: %v: %s", err, out)
		}
		return string(out)
	}
	helm("install", "factory", "../../deploy/helm/proofmill", "-f", values)
	kubectl(t, "", "-n", ns, "create", "job", "now", "--from=cronjob/factory")
	until(t, func() bool {
		s := kubectl(t, "", "-n", ns, "get", "job", "now", "-o", "jsonpath={.status.succeeded}/{.status.failed}")
		if strings.HasSuffix(s, "/1") {
			t.Fatal(kubectl(t, "", "-n", ns, "logs", "job/now"))
		}
		return strings.HasPrefix(s, "1/")
	})
	branches, pulls := f.seen(t, repo)
	if len(branches) != 1 || len(pulls) != 1 {
		t.Errorf("%v and %d requests: %s", branches, len(pulls), kubectl(t, "", "-n", ns, "logs", "job/now"))
	}
	if got := f.file(t, repo, "proofmill/T-1", program(1)); !strings.Contains(got, "$1 * $2") {
		t.Errorf("branch holds %q", got)
	}
	if left := kubectl(t, "", "-n", ns, "get", "pods,networkpolicies", "-l", "proofmill.sandbox=1", "-o", "name"); left != "" {
		t.Error("left over:", left)
	}

	// The service account can start sandboxes and cannot read secrets.
	can := func(verb, what string) bool {
		out, _ := exec.Command("kubectl", "--kubeconfig", config, "-n", ns, "auth", "can-i", verb, what, "--as", "system:serviceaccount:"+ns+":factory").Output()
		return strings.TrimSpace(string(out)) == "yes"
	}
	if can("get", "secrets") || can("create", "deployments") || !can("create", "pods") {
		t.Error("the rights of the service account are wrong")
	}

	// Now with the panel. Its settings are read-only, so the changes go to the volume, and the next run uses them.
	login := "https://login." + outer + ":8443"
	run("login", stubImage(t), "8443", "STUB_LOGIN="+login, "STUB_WHO=ada@example.com")
	var ca string
	until(t, func() bool {
		out, _ := exec.Command("kubectl", "--kubeconfig", config, "-n", outer, "logs", "login").Output()
		ca = string(out)
		return strings.Contains(ca, "END CERTIFICATE")
	})
	kubectl(t, "", "-n", ns, "create", "configmap", "policy", "--from-literal=ca.pem="+ca, "--from-literal=policy.yaml="+fmt.Sprintf(`version: 1
login: { issuer: %q, client_id: %s }
people:
  - { id: ada@example.com, role: admin }
`, login, op.Client))
	kubectl(t, `{"stringData":{"SSL_CERT_FILE":"/policy/ca.pem"}}`, "-n", ns, "patch", "secret", "keys", "--patch-file=/dev/stdin")
	kubectl(t, "", "-n", ns, "patch", "configmap", "tickets", "-p", fmt.Sprintf(`{"data":{"2.yaml":%q}}`, ticket(2, "wrong result")))
	more := filepath.Join(t.TempDir(), "panel.yaml")
	os.WriteFile(more, []byte(`panel: { enabled: true, url: "https://factory.example.com" }
volumes: [{ name: tickets, configMap: { name: tickets } }, { name: policy, configMap: { name: policy } }]
volumeMounts: [{ name: tickets, mountPath: /tickets }, { name: policy, mountPath: /policy, readOnly: true }]
config: { features: { gates: { "on": true, policy: /policy/policy.yaml }, model_choice: { prices: { other-model: { input: 1, output: 10 } } } } }
`), 0o600)
	helm("upgrade", "factory", "../../deploy/helm/proofmill", "-f", values, "-f", more)
	kubectl(t, "", "-n", ns, "rollout", "status", "deployment/factory-panel", "--timeout=90s")
	settings := kubectl(t, "", "-n", ns, "get", "configmap", "factory", "-o", "yaml")

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(ca))
	there := map[string]string{"factory.example.com:443": forward(t, config, ns, "service/factory-panel", "80"), strings.TrimPrefix(login, "https://"): forward(t, config, outer, "pod/login", "8443")}
	jar, _ := cookiejar.New(nil)
	me := browser{&http.Client{Jar: jar, Transport: &http.Transport{DialTLSContext: func(_ context.Context, _, address string) (net.Conn, error) {
		to := strings.TrimPrefix(there[address], "http://")
		if strings.HasPrefix(address, "factory.") { // here the TLS proxy of the company would stand
			return net.Dial("tcp", to)
		}
		return tls.Dial("tcp", to, &tls.Config{RootCAs: pool, ServerName: "login." + outer})
	}}}, "https://factory.example.com"}
	if page := me.page(t, "/setup", nil); !strings.Contains(page, "test-model") || strings.Contains(page, "Go back to factory.yaml") {
		t.Fatal("control:", page)
	}
	if review := me.change(t, "/setup/models", "model1", "other-model"); !strings.Contains(review, "keeps this in the data folder") {
		t.Error("the review does not say where the change goes:", review)
	}
	me.change(t, "/setup/limits", "usd_per_run", "2.5")
	if page := me.page(t, "/setup", nil); !strings.Contains(page, "Changed in the panel, and not in factory.yaml: US dollars for each run, model of the writer") {
		t.Error("the setup page hides the changes:", page)
	}
	finished := func(job string, args ...string) string {
		text := kubectl(t, "", "-n", ns, "create", "job", job, "--from=cronjob/factory", "--dry-run=client", "-o", "json")
		if len(args) > 0 {
			var j map[string]any
			json.Unmarshal([]byte(text), &j)
			pod := j["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			pod["containers"].([]any)[0].(map[string]any)["args"] = args
			b, _ := json.Marshal(j)
			text = string(b)
		}
		kubectl(t, text, "-n", ns, "create", "-f", "-")
		until(t, func() bool {
			s := kubectl(t, "", "-n", ns, "get", "job", job, "-o", "jsonpath={.status.succeeded}/{.status.failed}")
			return strings.HasPrefix(s, "1/") || strings.HasSuffix(s, "/1")
		})
		return kubectl(t, "", "-n", ns, "logs", "job/"+job)
	}
	if said := finished("doctor", "--config", "/factory/factory.yaml", "--data", "/data", "doctor"); !strings.Contains(said, "come from the panel and win over the config file: limits.usd_per_run, models.writer") {
		t.Error("doctor hides the changes:", said)
	}
	said := finished("second")
	if branches, _ := f.seen(t, repo); len(branches) != 2 {
		t.Errorf("%v: %s", branches, said)
	}
	if calls := kubectl(t, "", "-n", outer, "logs", "model"); !strings.Contains(calls, `"model":"test-model"`) || !strings.Contains(calls, `"model":"other-model"`) || strings.LastIndex(calls, "test-model") > strings.Index(calls, "other-model") {
		t.Error("the second job used another model:", calls)
	}
	if now := kubectl(t, "", "-n", ns, "get", "configmap", "factory", "-o", "yaml"); now != settings {
		t.Error("the panel changed the ConfigMap")
	}

	// And back to what the values of the chart say.
	form := filled(me.page(t, "/setup", nil))
	form.Set("step", "check")
	form = filled(me.page(t, "/setup/reset", form))
	form.Set("step", "save")
	if page := me.page(t, "/setup/reset", form); strings.Contains(page, "other-model") || !strings.Contains(page, "test-model") {
		t.Error("not back:", page)
	}
}

// forward opens a port of a pod on this machine.
func forward(t testing.TB, config, ns, pod, port string) string {
	t.Helper()
	cmd := exec.Command("kubectl", "--kubeconfig", config, "-n", ns, "port-forward", "--address", "127.0.0.1", pod, ":"+port)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	b := make([]byte, 200)
	n, _ := out.Read(b)
	_, rest, _ := strings.Cut(string(b[:n]), "127.0.0.1:")
	local, _, _ := strings.Cut(rest, " ")
	if local == "" {
		t.Fatal("no forwarded port: ", string(b[:n]))
	}
	go func() { // read on, or the program blocks
		for {
			if _, err := out.Read(b); err != nil {
				return
			}
		}
	}()
	return "http://127.0.0.1:" + local
}
