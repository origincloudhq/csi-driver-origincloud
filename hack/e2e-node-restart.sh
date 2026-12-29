#!/usr/bin/env bash
# Replaces the node plugin's pod on a throwaway kind cluster, and checks that
# its driver container runs every time:
#
# - with deploy/node.yaml, replaced twice: no mount under the node's /dev is
#   left behind, and a disk that appears later shows up in the container;
# - updated from v0.3.0's deploy/node.yaml, which left a dead mount at the
#   node's /dev/termination-log: first that the fault is there (a replaced pod
#   of v0.3.0 can't start), then that applying deploy/node.yaml is enough.
#
# The kind node has no metadata service, so the plugin isn't registered with
# the kubelet and the pod doesn't become ready: only driver is looked at.
#
# The driver's image is built from this checkout under the name
# deploy/node.yaml gives it; the other images, v0.3.0's among them, are
# pulled. All are loaded into the node, which pulls none itself.
#
# kubectl runs inside the kind node, so none is needed here, and neither is
# access to the cluster's API port.
#
# Needs docker, kind, jq and the git tag v0.3.0.
set -euo pipefail

cd "$(dirname "$0")/.."

OLD_VERSION=v0.3.0
KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
cluster="csi-e2e-$$"
node="${cluster}-control-plane"
selector=app.kubernetes.io/name=origincloud-csi-node
timeout=300

work="$(mktemp -d)"
# kind writes the cluster's kubeconfig here: the user's is neither read nor
# changed.
export KUBECONFIG="${work}/kubeconfig"

# The node's own kubectl.
kubectl() { docker exec -i "${node}" kubectl --kubeconfig /etc/kubernetes/admin.conf "$@"; }

image_of() { awk '$1 == "image:" && $2 ~ /csi-driver-origincloud:/ { print $2 }' "$1"; }

step() { echo; echo "--- $*"; }

fail() {
  echo "FAIL: $*" >&2
  kubectl -n kube-system describe pods -l "${selector}" >&2 || true
  kubectl -n kube-system logs -l "${selector}" -c driver --tail=50 >&2 || true
  docker exec "${node}" grep ' /dev' /proc/1/mountinfo >&2 || true
  exit 1
}

cleanup() {
  kind delete cluster --name "${cluster}" >/dev/null 2>&1 ||
    { sleep 30 && kind delete cluster --name "${cluster}" >/dev/null 2>&1; } ||
    echo "could not delete the kind cluster ${cluster}" >&2
  rm -rf "${work}"
}
trap cleanup EXIT

# The node plugin's pod that isn't being deleted, as JSON; empty if none.
node_pod() {
  kubectl -n kube-system get pods -l "${selector}" -o json |
    jq -c 'first(.items[] | select(.metadata.deletionTimestamp == null)) // empty'
}

# wait_driver <image> <jq filter on driver's status>: waits for a pod of that
# image whose driver status passes the filter, and prints the pod's name.
wait_driver() {
  local pod deadline=$((SECONDS + timeout))
  while ((SECONDS < deadline)); do
    pod="$(node_pod)"
    if [[ -n "${pod}" ]] && jq -e --arg image "$1" \
      "any(.spec.containers[]; .name == \"driver\" and .image == \$image)
       and any(.status.containerStatuses[]?; .name == \"driver\" and ($2))" \
      <<<"${pod}" >/dev/null; then
      jq -r .metadata.name <<<"${pod}"
      return
    fi
    sleep 2
  done
  return 1
}

# driver_runs <image>: driver runs, has not restarted, and keeps running.
driver_runs() {
  local pod
  pod="$(wait_driver "$1" '.state.running != null')" || fail "driver of $1 didn't start"
  sleep 10
  wait_driver "$1" '.state.running != null and .restartCount == 0' >/dev/null ||
    fail "driver of $1 didn't keep running"
  echo "${pod}: driver runs"
}

replace_pod() {
  local pod
  pod="$(node_pod | jq -r .metadata.name)"
  echo "deleting ${pod}"
  kubectl -n kube-system delete pod "${pod}" --wait --timeout="${timeout}s"
}

# Removes the DaemonSet of a manifest and waits for its pod to be gone.
remove() {
  kubectl -n kube-system delete -f - --wait --timeout="${timeout}s" <"$1"
  kubectl -n kube-system wait --for=delete pod -l "${selector}" --timeout="${timeout}s"
}

# Waits until the node's mount at /dev/termination-log is of a deleted file.
wait_dead_mount() {
  local deadline=$((SECONDS + timeout))
  while ((SECONDS < deadline)); do
    if docker exec "${node}" awk '$5 == "/dev/termination-log" && $4 ~ /\/\/deleted$/ { found = 1 }
      END { exit !found }' /proc/1/mountinfo; then
      return
    fi
    sleep 2
  done
  return 1
}

# The mount points at and under the node's /dev.
dev_mounts() {
  docker exec "${node}" awk '$5 == "/dev" || index($5, "/dev/") == 1 { print $5 }' /proc/1/mountinfo | sort
}

termination_log_mounts() { dev_mounts | grep -c '^/dev/termination-log$' || true; }

# The manifests are read here and piped to the node.
apply() { kubectl -n kube-system apply -f - <"$1"; }

new_manifest=deploy/node.yaml
new_image="$(image_of "${new_manifest}")"
old_manifest="${work}/node-${OLD_VERSION}.yaml"
git show "${OLD_VERSION}:deploy/node.yaml" >"${old_manifest}"
old_image="$(image_of "${old_manifest}")"
[[ "${new_image}" != "${old_image}" ]] || fail "deploy/node.yaml still names ${old_image}"

step "build ${new_image}"
docker build --quiet --build-arg VERSION="${new_image##*:}" -t "${new_image}" .

step "create the kind cluster ${cluster}"
kind create cluster --name "${cluster}" --image "${KIND_NODE_IMAGE}" --wait "${timeout}s"
platform="linux/$(docker version --format '{{.Server.Arch}}')"
awk '$1 == "image:" { print $2 }' "${new_manifest}" "${old_manifest}" | sort -u |
  while read -r image; do
    [[ "${image}" == "${new_image}" ]] || docker pull --quiet --platform "${platform}" "${image}"
    # Only the node's platform: kind fails to load a multi-platform image of
    # which only one is present.
    docker save --platform "${platform}" -o "${work}/image.tar" "${image}"
    kind load image-archive "${work}/image.tar" --name "${cluster}"
  done
before="$(dev_mounts)"

step "${new_image##*:}: install"
apply "${new_manifest}"
driver_runs "${new_image}"

for round in 1 2; do
  step "${new_image##*:}: replacement ${round}"
  replace_pod
  driver_runs "${new_image}"
  [[ "$(termination_log_mounts)" == 0 ]] || fail "the node has a mount at /dev/termination-log"
  left="$(comm -13 <(echo "${before}") <(dev_mounts))"
  [[ -z "${left}" ]] || fail "mounts left under the node's /dev: ${left}"
  echo "no mount left under the node's /dev"
done

step "a disk that appears while the driver runs"
pod="$(node_pod | jq -r .metadata.name)"
docker exec "${node}" mknod /dev/e2e-disk b 7 200
kubectl -n kube-system exec "${pod}" -c driver -- test -b /dev/e2e-disk ||
  fail "the new disk isn't in the driver's /dev"
docker exec "${node}" rm /dev/e2e-disk
echo "the driver sees it"

step "${OLD_VERSION}: install"
remove "${new_manifest}"
apply "${old_manifest}"
driver_runs "${old_image}"

step "${OLD_VERSION}: a replaced pod can't start"
# The fault shows when the old pod's directory is gone before the new pod's
# driver starts, as it was on the nodes where it was seen. A replacement that
# is quicker than that just mounts on top, so the old pod goes first here.
remove "${old_manifest}"
wait_dead_mount || fail "${OLD_VERSION} left no dead mount at /dev/termination-log"
echo "the node has a mount on a deleted file at /dev/termination-log"
apply "${old_manifest}"
# The kubelet's error, while the container waits or after its last attempt.
broken='[.state.waiting.message, .state.terminated.message, .lastState.terminated.message]
  | any(. != null and test("/dev/termination-log.*no such file or directory"))'
wait_driver "${old_image}" "${broken}" >/dev/null ||
  fail "driver of ${OLD_VERSION} didn't fail to start: the test no longer shows the fault"
node_pod | jq -r '.status.containerStatuses[] | select(.name == "driver")
  | .state.waiting.message, .lastState.terminated.message | values'

step "update to ${new_image##*:}, with the dead mount on the node"
apply "${new_manifest}"
driver_runs "${new_image}"
dead="$(termination_log_mounts)"

step "${new_image##*:}: a replacement on the updated node"
replace_pod
driver_runs "${new_image}"
[[ "$(termination_log_mounts)" == "${dead}" ]] || fail "the driver left another mount at /dev/termination-log"

echo
echo "OK"
