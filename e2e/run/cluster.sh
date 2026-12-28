#!/usr/bin/env bash
# Makes or removes the kind cluster of the Kubernetes tests. It has its own kubeconfig file, so no
# context of this user is read or changed.
#   cluster.sh up <kubeconfig>    cluster.sh down <kubeconfig>
set -euo pipefail
name=proofmill-run
config=$2
export KUBECONFIG=$config
case $1 in
down) kind delete cluster --name "$name" --kubeconfig "$config" ;;
up)
  kind get clusters 2>/dev/null | grep -qx "$name" ||
    kind create cluster --name "$name" --kubeconfig "$config" --wait 180s --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking: { apiServerAddress: 127.0.0.1 }
nodes: [{ role: control-plane }]
YAML
  # gVisor (Apache-2.0) runs inside the node only.
  docker exec "$name-control-plane" sh -euc '
    [ -x /usr/local/bin/runsc ] && exit 0
    cd /usr/local/bin
    url=https://storage.googleapis.com/gvisor/releases/release/latest/$(uname -m)
    for f in runsc containerd-shim-runsc-v1; do
      curl -fsSL --retry 3 -O "$url/$f" -O "$url/$f.sha512"
      sha512sum -c "$f.sha512"
      chmod 755 "$f"
    done
    printf "\n[plugins.\"io.containerd.cri.v1.runtime\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n" >> /etc/containerd/config.toml
    systemctl restart containerd'
  for _ in $(seq 60); do kubectl get --raw /readyz >/dev/null 2>&1 && break; sleep 1; done
  kubectl apply -f - <<'YAML'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: { name: gvisor }
handler: runsc
YAML
  ;;
esac
