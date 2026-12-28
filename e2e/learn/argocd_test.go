package learn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const argoVersion = "v3.6.1"

// liveBound is the longest that Argo CD may take for one release. On a busy machine most of it is
// the start of the pod.
const liveBound = 4 * time.Minute

const manifest = `apiVersion: apps/v1
kind: Deployment
metadata: { name: shop }
spec:
  progressDeadlineSeconds: 10
  selector: { matchLabels: { app: shop } }
  template:
    metadata: { labels: { app: shop }, annotations: { release: one } }
    spec:
      terminationGracePeriodSeconds: 0
      containers:
        - { name: shop, image: "quay.io/argoproj/argocd:` + argoVersion + `", command: [sleep, "1000000"] }
`

// TestArgoCDReleases needs kind, kubectl, about 3 GB of memory and a few minutes. It makes a cluster
// of its own and never reads the kubeconfig of the user.
func TestArgoCDReleases(t *testing.T) {
	if os.Getenv("PROOFMILL_LEARN_KIND") != "1" {
		t.Skip("set PROOFMILL_LEARN_KIND=1 to run Argo CD in a kind cluster")
	}
	s, _ := start(t)
	cluster := "proofmill-learn-" + random()[:6]
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	do := func(stdin, name string, args ...string) string {
		t.Helper()
		c := exec.Command(name, args...)
		c.Env, c.Stdin = append(os.Environ(), "KUBECONFIG="+kubeconfig), strings.NewReader(stdin)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, args[0], err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { exec.Command("kind", "delete", "cluster", "--name", cluster, "--kubeconfig", kubeconfig).Run() })
	do("", "kind", "create", "cluster", "--name", cluster, "--kubeconfig", kubeconfig, "--wait", "120s")
	docker(t, "network", "connect", "kind", s.name)

	resp, err := http.Get("https://raw.githubusercontent.com/argoproj/argo-cd/" + argoVersion + "/manifests/install.yaml")
	if err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp.Status, err)
	}
	var keep []string
	for _, doc := range strings.Split(string(all), "\n---\n") {
		if strings.Contains(doc, "kind: Deployment") && (strings.Contains(doc, "\n  name: argocd-dex-server\n") ||
			strings.Contains(doc, "\n  name: argocd-notifications-controller\n") || strings.Contains(doc, "\n  name: argocd-applicationset-controller\n")) {
			continue
		}
		keep = append(keep, doc)
	}
	kubectl := func(stdin string, args ...string) string { t.Helper(); return do(stdin, "kubectl", args...) }
	kubectl("", "create", "namespace", "argocd")
	kubectl(strings.Join(keep, "\n---\n"), "apply", "-n", "argocd", "--server-side", "-f", "-")
	kubectl("", "patch", "configmap", "argocd-cmd-params-cm", "-n", "argocd", "--type", "merge", "-p", `{"data":{"server.insecure":"true"}}`)
	kubectl("", "rollout", "restart", "-n", "argocd", "deployment/argocd-server")
	for _, w := range []string{"deployment/argocd-redis", "deployment/argocd-repo-server", "deployment/argocd-server", "statefulset/argocd-application-controller"} {
		kubectl("", "rollout", "status", "-n", "argocd", w, "--timeout", "420s")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	forward := exec.Command("kubectl", "port-forward", "-n", "argocd", "--address", "127.0.0.1", "service/argocd-server", fmt.Sprintf("%d:80", port))
	forward.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)
	if err := forward.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forward.Process.Kill(); forward.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1", port)

	password := kubectl("", "get", "secret", "-n", "argocd", "argocd-initial-admin-secret", "-o", "go-template={{.data.password | base64decode}}")
	login, _ := json.Marshal(map[string]string{"username": "admin", "password": password})
	var session struct{ Token string }
	for i := 0; session.Token == ""; i++ {
		if resp, err := http.Post(base+"/session", "application/json", bytes.NewReader(login)); err == nil {
			json.NewDecoder(resp.Body).Decode(&session)
			resp.Body.Close()
		}
		if i == 60 {
			t.Fatal("no session")
		}
		time.Sleep(500 * time.Millisecond)
	}

	type status struct {
		Status struct {
			Health struct{ Status string }
			Sync   struct{ Status, Revision string }
		}
	}
	// wait returns when Argo CD has rolled out this commit with this health. On a busy machine a good
	// release may be Degraded for a moment first, because its pod starts too late.
	wait := func(name, commit, health string) {
		t.Helper()
		var now status
		for began := time.Now(); time.Since(began) < liveBound; time.Sleep(time.Second) {
			req, _ := http.NewRequest("GET", base+"/applications/"+name+"?refresh=normal", nil)
			req.Header.Set("Authorization", "Bearer "+session.Token)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				now = status{}
				json.NewDecoder(resp.Body).Decode(&now)
				resp.Body.Close()
			}
			if now.Status.Sync.Revision == commit && now.Status.Sync.Status == "Synced" && now.Status.Health.Status == health {
				return
			}
		}
		t.Fatalf("%s did not become %s: %+v", name, health, now)
	}

	for _, c := range []struct{ name, change, health string }{
		{"healthy", "s/release: one/release: two/", "Healthy"},
		{"broken", "s/command: .sleep/command: [no-such-program/", "Degraded"},
	} {
		files := map[string]string{"deploy/app.yaml": manifest}
		for k, v := range app {
			files[k] = v
		}
		repo := s.repo(t, "argo-"+c.name, files)
		kubectl("", "create", "namespace", c.name)
		kubectl(fmt.Sprintf(`{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","metadata":{"name":%q,"namespace":"argocd"},
"spec":{"project":"default","source":{"repoURL":"http://%s:3000/%s.git","path":"deploy","targetRevision":"main"},
"destination":{"server":"https://kubernetes.default.svc","namespace":%q},"syncPolicy":{"automated":{}}}}`, c.name, s.name, repo, c.name), "apply", "-f", "-")
		wait(c.name, s.branches(t, repo)["main"], "Healthy")
		j := newJob(t, []string{repo}, strings.Replace(ticket, "files: [times.sh]", "files: [times.sh, deploy/app.yaml]", 1),
			fix+"; sed -i '"+c.change+"' deploy/app.yaml", "",
			fmt.Sprintf("  after_merge: { on: true, settle_minutes: 0, argocd_token: \"env:ARGO_TOKEN\", targets: { %s: [{ kind: argocd, ref: %q }] } }\n", repo, base+"/applications/"+c.name))
		j.env = append(j.env, "ARGO_TOKEN="+session.Token)
		commit := s.merge(t, repo, opened(t, j, repo), "merge")
		wait(c.name, commit, c.health)
		out := j.must(t, "after-merge")
		p := s.pulls(t, repo)
		if c.name == "healthy" && len(p) != 1 {
			t.Errorf("a healthy release was reverted: %s", out)
		}
		if c.name == "broken" {
			if len(p) != 2 || !p[0].Draft && !p[1].Draft {
				t.Fatalf("no draft revert: %s\n%+v", out, p)
			}
			for _, r := range p {
				if r.Draft && !strings.Contains(r.Body, "health Degraded") {
					t.Errorf("the revert does not say why: %s", r.Body)
				}
			}
			if s.branches(t, repo)["main"] != commit {
				t.Error("main moved without a person")
			}
		}
	}
	if log := docker(t, "ps", "-a", "--format", "{{.Names}}", "--filter", "name="+cluster); !strings.Contains(log, cluster) {
		t.Error("this did not run in the cluster of the test")
	}
}
