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
  # gVisor (Apache-2.0) runs inside the node only. The node has no zstd, so this machine unpacks it.
  if ! docker exec "$name-control-plane" test -d /usr/local/bin/gvisor-bin; then
    dir=$(mktemp -d)
    trap 'rm -rf "$dir"' EXIT
    url=https://storage.googleapis.com/gvisor/releases/release/20261228/$(docker exec "$name-control-plane" uname -m)
    (cd "$dir" && curl -fsSL --retry 3 -O "$url/gvisor.tar.zstd" -O "$url/gvisor.tar.zstd.sha512" &&
      shasum -a 512 -c gvisor.tar.zstd.sha512 && mkdir out && tar -xf gvisor.tar.zstd -C out)
    docker cp "$dir/out/." "$name-control-plane:/usr/local/bin/"
    docker exec "$name-control-plane" sh -euc '
      grep -q runsc /etc/containerd/config.toml || printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n" >> /etc/containerd/config.toml
      systemctl restart containerd'
  fi
  for _ in $(seq 60); do kubectl get --raw /readyz >/dev/null 2>&1 && break; sleep 1; done
  kubectl apply -f - <<'YAML'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: { name: gvisor }
handler: runsc
YAML
  ;;
esac
