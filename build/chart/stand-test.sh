#!/usr/bin/env bash
# Installs the chart on a Talos stand in Docker, waits until the hub is
# ready, uninstalls it and checks that the stand is as it was
# (make chart-test-stand).
#
#   STAND_DIR=<dir> TALOSCTL=<talosctl> build/chart/stand-test.sh <chart directory>
#
# STAND_DIR holds the stand's kubeconfig and talosconfig. The stand is named
# by STAND (default minosd-stand2); its kube context must be admin@$STAND.
# Only a stand whose name starts with "minosd-" is accepted, and every call
# names its files and its context: nothing reads the user's own kubeconfig
# or changes a current context.
#
# The image goes from this machine to the stand without a remote registry: a
# registry container that lives for the test takes the image on 127.0.0.1,
# and a second one, reading the same storage, answers on 127.0.0.1:5005
# inside the network namespace of each node, where the node's container
# runtime pulls from it. Both are removed afterwards, with the image the
# nodes pulled.
#
# Takes HELM, KO, KO_CONFIG_PATH, IMAGE_MAIN, MINOSD_VERSION, IMAGE_LABELS and
# SOURCE_DATE_EPOCH from the environment (the Makefile sets them).
set -euo pipefail

chart=${1:?usage: $0 <chart directory>}
: "${HELM:?}" "${KO:?}" "${KO_CONFIG_PATH:?}" "${IMAGE_MAIN:?}" "${MINOSD_VERSION:?}" "${SOURCE_DATE_EPOCH:?}"
: "${STAND_DIR:?set STAND_DIR to the directory that holds the kubeconfig and talosconfig of the stand}"
: "${TALOSCTL:?set TALOSCTL to the talosctl of the Talos version of the stand}"
STAND=${STAND:-minosd-stand2}
IMAGE_LABELS=${IMAGE_LABELS:-}
export DOCKER_HOST=${DOCKER_HOST:-unix://$HOME/.docker/run/docker.sock}

# The registry of the test: distribution, pinned by the digest of its index.
REGISTRY_IMAGE=docker.io/library/registry:3.1.2@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c
NODE_PORT=5005
NS=minosd-chart-test
RELEASE=minosd
TAG=minosd-chart-test-$$

say() { echo "chart-test-stand: $*"; }
fail() { echo "chart-test-stand: $*" >&2; exit 1; }

case "$STAND" in minosd-*) ;; *) fail "refusing stand '$STAND': only stands named minosd-* are ours" ;; esac
CTX=admin@$STAND
KCFG=$STAND_DIR/kubeconfig
TCFG=$STAND_DIR/talosconfig
[ -f "$KCFG" ] && [ -f "$TCFG" ] || fail "no kubeconfig or talosconfig in $STAND_DIR"
kubectl --kubeconfig "$KCFG" config get-contexts -o name | grep -qx "$CTX" ||
  fail "$KCFG has no context $CTX"

kube() { kubectl --kubeconfig "$KCFG" --context "$CTX" "$@"; }
helmk() { "$HELM" --kubeconfig "$KCFG" --kube-context "$CTX" "$@"; }
talos() { "$TALOSCTL" --talosconfig "$TCFG" "$@"; }

nodes=$(docker ps --filter "label=talos.cluster.name=$STAND" --format '{{.Names}}')
[ -n "$nodes" ] || fail "no node containers of $STAND are running"
nodeIPs=$(kube get nodes -o jsonpath='{range .items[*]}{.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}')
kube get namespace "$NS" >/dev/null 2>&1 && fail "namespace $NS exists already: a previous run did not clean up"

# What the stand holds before, to compare with afterwards.
snapshot() {
  kube get namespaces,persistentvolumes,clusterroles,clusterrolebindings,customresourcedefinitions,storageclasses,priorityclasses,validatingwebhookconfigurations,mutatingwebhookconfigurations -o name | sort
  for ip in $nodeIPs; do talos -n "$ip" image list | awk 'NR > 1 { print $1, $2 }'; done | sort
  docker ps -a --format '{{.Names}}' | grep '^minosd-chart-test' || true
  docker volume ls --format '{{.Name}}' | grep '^minosd-chart-test' || true
}
before=$(snapshot)

digest=""
cleanup() {
  set +e
  helmk status "$RELEASE" -n "$NS" >/dev/null 2>&1 && helmk uninstall "$RELEASE" -n "$NS" --wait --timeout 2m >/dev/null
  kube get namespace "$NS" >/dev/null 2>&1 && kube delete namespace "$NS" --wait --timeout 2m >/dev/null
  if [ -n "$digest" ]; then
    for ip in $nodeIPs; do
      talos -n "$ip" image list | awk 'NR > 1 { print $2 }' | grep "^localhost:$NODE_PORT/minosd" |
        while read -r ref; do talos -n "$ip" image remove "$ref" >/dev/null; done
    done
  fi
  for c in $(docker ps -a --format '{{.Names}}' | grep "^$TAG"); do docker rm -f "$c" >/dev/null; done
  docker volume rm "$TAG" >/dev/null 2>&1
  return 0
}
trap cleanup EXIT

say "registry for the test, on 127.0.0.1"
docker volume create "$TAG" >/dev/null
docker run -d --name "$TAG-push" -p 127.0.0.1::5000 -v "$TAG:/var/lib/registry" "$REGISTRY_IMAGE" >/dev/null
port=$(docker port "$TAG-push" 5000/tcp | head -1 | sed 's/.*://')
for _ in $(seq 30); do curl -fsS "http://127.0.0.1:$port/v2/" >/dev/null 2>&1 && break; sleep 1; done

say "building the image with ko into it"
read -ra labels <<<"$IMAGE_LABELS"
ref=$(KO_DOCKER_REPO="127.0.0.1:$port/minosd" "$KO" build --bare --sbom=none "${labels[@]}" "$IMAGE_MAIN")
digest=${ref##*@}
case "$digest" in sha256:*) ;; *) fail "ko printed no digest: $ref" ;; esac
say "image minosd@$digest"

say "serving it inside each node's network namespace on 127.0.0.1:$NODE_PORT"
for node in $nodes; do
  # The storage is mounted read-only; both listeners are on the node's
  # loopback only.
  docker run -d --name "$TAG-serve-$node" --network "container:$node" -v "$TAG:/var/lib/registry:ro" \
    -e REGISTRY_HTTP_ADDR=127.0.0.1:$NODE_PORT -e REGISTRY_HTTP_DEBUG_ADDR=127.0.0.1:$((NODE_PORT + 1)) \
    "$REGISTRY_IMAGE" >/dev/null
done
sleep 2
for node in $nodes; do
  [ "$(docker inspect -f '{{.State.Running}}' "$TAG-serve-$node")" = true ] ||
    fail "the registry in $node did not start: $(docker logs "$TAG-serve-$node" 2>&1 | tail -3)"
done

say "namespace $NS, enforcing Pod Security \"restricted\""
kube create namespace "$NS" >/dev/null
kube label namespace "$NS" pod-security.kubernetes.io/enforce=restricted \
  pod-security.kubernetes.io/enforce-version=latest >/dev/null

say "helm install, waiting for the pod to be ready (its readiness probe is /readyz)"
helmk install "$RELEASE" "$chart" -n "$NS" --wait --timeout 3m \
  --set image.repository="localhost:$NODE_PORT/minosd" --set image.digest="$digest" \
  --set persistence.enabled=false \
  --set hub.publicURL=https://minosd.invalid \
  --set hub.link.publicAddress=minosd.invalid:8443 \
  --set hub.oidc.issuer=https://idp.invalid --set hub.oidc.clientID=minosd-chart-test >/dev/null ||
  { kube -n "$NS" get pods,events 2>&1 | tail -20; fail "the release did not become ready"; }

pod=$(kube -n "$NS" get pods -l app.kubernetes.io/instance="$RELEASE" -o jsonpath='{.items[0].metadata.name}')
image=$(kube -n "$NS" get pod "$pod" -o jsonpath='{.status.containerStatuses[0].imageID}')
case "$image" in *"@$digest") ;; *) fail "the pod runs $image, not the image built ($digest)" ;; esac
for path in healthz readyz; do
  got=$(kube get --raw "/api/v1/namespaces/$NS/services/http:$RELEASE-ops:ops/proxy/$path")
  say "/$path answers: $got"
done
# The hub made its link CA on the data volume, as the user and with the
# security context the chart gives it, and loaded it back from there.
kube -n "$NS" logs "$pod" | grep -q 'a new link CA was created' ||
  { kube -n "$NS" logs "$pod" | tail -5; fail "the hub's log does not say that it created its link CA"; }
kube -n "$NS" logs "$pod" | grep -q 'the agent link listens' || fail "the hub's log does not say that the agent link listens"
kube -n "$NS" get service "$RELEASE-link" >/dev/null || fail "no Service $RELEASE-link"
say "the hub created its link CA on the data volume and the agent link listens"
say "pod $pod ran as $(kube -n "$NS" get pod "$pod" -o jsonpath='{.spec.securityContext.runAsUser}') in a restricted namespace"

say "helm uninstall"
start=$(date +%s)
helmk uninstall "$RELEASE" -n "$NS" --wait --timeout 2m >/dev/null
# The pod ends after its preStop sleep, the drain delay and the requests in
# flight, within its grace period.
grace=$(kube -n "$NS" get pod "$pod" -o jsonpath='{.spec.terminationGracePeriodSeconds}' 2>/dev/null || echo 0)
kube -n "$NS" wait --for=delete "pod/$pod" --timeout=120s >/dev/null 2>&1 || fail "pod $pod did not end"
took=$(($(date +%s) - start))
say "the pod ended ${took}s after uninstall began (grace period ${grace}s)"
left=$(kube -n "$NS" get all,configmaps,secrets,persistentvolumeclaims,networkpolicies,poddisruptionbudgets,serviceaccounts -o name |
  grep -v -e '^configmap/kube-root-ca.crt$' -e '^serviceaccount/default$' || true)
[ -z "$left" ] || fail "helm uninstall left: $left"

trap - EXIT
cleanup
after=$(snapshot)
if [ "$before" != "$after" ]; then
  diff <(echo "$before") <(echo "$after") >&2 || true
  fail "the stand differs from before the test"
fi
say "passed: installed, ready, uninstalled, and the stand is as it was"
