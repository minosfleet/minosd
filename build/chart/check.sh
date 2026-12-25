#!/usr/bin/env bash
# The checks of the Helm chart (make chart-check).
#
#   build/chart/check.sh <chart directory>
#
# Besides lint and schema validation it holds the chart to its promises: the
# pods are "restricted", no Secret is rendered, and the hub's link CA is on
# the data volume and nowhere else. The chart of the tree names no image
# digest and refuses to render without one: every render here starts from
# image-values.yaml, as an installer of the tree's chart must, and then reads
# the values file under test, which may override it. Last, render-test.sh
# checks what given values render, NOTES.txt included.
#
# Takes HELM, KUBECONFORM, KUBE_VERSIONS, KUBE_SCHEMAS and SHA256SUM
# from the environment (the Makefile sets them). Fails on the first problem
# and says which values file and which check it was.
set -euo pipefail

chart=${1:?usage: $0 <chart directory>}
: "${HELM:?}" "${KUBECONFORM:?}" "${KUBE_VERSIONS:?}" "${KUBE_SCHEMAS:?}" "${SHA256SUM:?}"
here=$(cd "$(dirname "$0")" && pwd)
image=$here/image-values.yaml

fail() { echo "chart-check: $*" >&2; exit 1; }

shopt -s nullglob
valuesFiles=("$chart"/ci/*-values.yaml)
refused=("$here"/refused/*.yaml)
[ ${#valuesFiles[@]} -gt 0 ] || fail "no values files in $chart/ci"
[ ${#refused[@]} -gt 0 ] || fail "no refused values files in $here/refused"

# count <pattern> <text>: how many lines of the text are exactly the pattern,
# leading spaces aside.
count() { grep -cxE "[[:space:]]*$1" <<<"$2" || true; }

# The schemas are the files of the commit the Makefile names, unchanged: an
# edit of one would let a wrong manifest through. The two lists are compared as
# text, so a file without a digest and a digest without a file are red too.
if ! differs=$(diff "$here/schemas/SHA256SUMS" <(cd "$here/schemas" && $SHA256SUM v*/*.json)); then
  echo "$differs" >&2
  fail "the files of build/chart/schemas are not the ones SHA256SUMS names: make chart-schemas fetches them anew"
fi

# conforms <Kubernetes version> <manifests>: kubeconform takes them.
conforms() {
  local out
  if out=$("$KUBECONFORM" -strict -summary -kubernetes-version "$1" -schema-location "$KUBE_SCHEMAS" <<<"$2" 2>&1); then
    echo "$out"; return 0
  fi
  echo "$out" >&2
  ! grep -q 'could not find schema' <<<"$out" ||
    echo "chart-check: a kind is new (add it to KUBE_SCHEMA_FILES of the Makefile) or a Kubernetes version is; then run make chart-schemas" >&2
  return 1
}

for values in "${valuesFiles[@]}"; do
  name=$(basename "$values")
  "$HELM" lint --strict --quiet "$chart" -f "$image" -f "$values" >/dev/null ||
    fail "helm lint --strict fails with $name"
  for k in $KUBE_VERSIONS; do
    rendered=$("$HELM" template minosd "$chart" --namespace minosd --kube-version "$k" -f "$image" -f "$values") ||
      fail "helm template fails with $name for Kubernetes $k"
    conforms "$k" "$rendered" || fail "kubeconform refuses what $name renders for Kubernetes $k"
  done

  # Pod Security Standards "restricted", and the rest of the chart's promises,
  # for every Deployment rendered. The API server's own check of "restricted"
  # runs in make chart-test-stand.
  pods=$("$HELM" template minosd "$chart" --namespace minosd -f "$image" -f "$values" --show-only templates/deployment.yaml)
  n=$(count 'kind: Deployment' "$pods")
  [ "$n" -ge 1 ] || fail "$name renders no Deployment"
  for line in 'runAsNonRoot: true' 'allowPrivilegeEscalation: false' 'privileged: false' \
      'readOnlyRootFilesystem: true' 'automountServiceAccountToken: false' '- ALL' \
      'path: /healthz' 'path: /readyz' 'sleep:' 'type: Recreate'; do
    got=$(count "$line" "$pods")
    case "$line" in
      runAsNonRoot*) want=$((2 * n)) ;;   # pod and container
      path:\ /healthz) want=$((2 * n)) ;; # startup and liveness
      *) want=$n ;;
    esac
    [ "$got" -eq "$want" ] || fail "$name: \"$line\" appears $got times in $n Deployments, expected $want"
  done
  [ "$(count 'type: RuntimeDefault' "$pods")" -eq $((2 * n)) ] || fail "$name: seccomp RuntimeDefault missing"
  [ "$(count 'drop:' "$pods")" -eq "$n" ] || fail "$name: capabilities are not all dropped"
  ! grep -qE '^[[:space:]]*(hostNetwork|hostPID|hostIPC|hostPath|add):' <<<"$pods" ||
    fail "$name: a host namespace, a host path or an added capability"

  # The agent link and its CA. A pod that serves the link has the link port,
  # the address agents reach it at, and the two files of the link CA on the
  # data volume, where the hub creates them itself at its first start. The
  # hub refuses a CA key that is a link, that root owns or that the group
  # can read, so the files must not come from a Secret, a ConfigMap or a
  # projected volume, and the kubelet must not give the volume's files the
  # group's bits at every start.
  links=$(count 'minosd.io/serves-link: "true"' "$pods")
  [ $((links + $(count 'minosd.io/serves-link: "false"' "$pods"))) -eq "$n" ] ||
    fail "$name: not every pod says whether it serves the agent link"
  for line in '- name: MINOSD_LINK_LISTEN' '- name: MINOSD_LINK_CA_CERT_FILE' \
      '- name: MINOSD_LINK_CA_KEY_FILE' 'value: /var/lib/minosd/link-ca.crt' 'value: /var/lib/minosd/link-ca.key' \
      'containerPort: 8443'; do
    [ "$(count "$line" "$pods")" -eq "$links" ] ||
      fail "$name: \"$line\" appears $(count "$line" "$pods") times for $links pods that serve the agent link"
  done
  # The address agents reach the link at is on every pod that serves the
  # link or the API: the API names it in every attach link it makes, and
  # without it refuses to make one.
  apis=$(count '- --role=api' "$pods")
  [ "$(count '- name: MINOSD_LINK_PUBLIC_ADDRESS' "$pods")" -eq $((links + apis)) ] ||
    fail "$name: MINOSD_LINK_PUBLIC_ADDRESS appears $(count '- name: MINOSD_LINK_PUBLIC_ADDRESS' "$pods") times for $links pods that serve the agent link and $apis that serve only the API"
  [ "$(grep -c 'link-ca' <<<"$pods" || true)" -eq $((2 * links)) ] ||
    fail "$name: the link CA is named somewhere besides its two paths on the data volume"
  [ "$(count 'fsGroupChangePolicy: OnRootMismatch' "$pods")" -eq "$n" ] && ! grep -q 'fsGroupChangePolicy: Always' <<<"$pods" ||
    fail "$name: fsGroupChangePolicy is not OnRootMismatch: the link CA key would get the group's bits at each start"
  # The pods with the data volume: every pod with SQLite, whose file is
  # there; with PostgreSQL (the connection string file is set) only the pods
  # that serve the agent link, whose CA is there.
  data=$n
  [ "$(count '- name: MINOSD_STORE_DSN_FILE' "$pods")" -eq 0 ] || data=$links
  # Exactly one mount at or below the data directory in each of them: the
  # volume "data", whole, and that volume is a claim or an emptyDir.
  [ "$(grep -cE '^[[:space:]]*mountPath: /var/lib/minosd(/.*)?$' <<<"$pods" || true)" -eq "$data" ] &&
    [ "$(count 'mountPath: /var/lib/minosd' "$pods")" -eq "$data" ] && ! grep -q 'subPath' <<<"$pods" ||
    fail "$name: something besides the whole data volume is mounted at or below /var/lib/minosd, where the link CA is, or the volume is on $(count 'mountPath: /var/lib/minosd' "$pods") pods, not $data"
  after=$(awk '/^[[:space:]]*- name: data$/ { getline; sub(/^[[:space:]]+/, ""); print }' <<<"$pods" | sort | uniq -c | sed 's/^ *//')
  case "$data:$after" in
    0:) ;;
    "$data:$data mountPath: /var/lib/minosd"$'\n'"$data persistentVolumeClaim:") ;;
    "$data:$data emptyDir: {}"$'\n'"$data mountPath: /var/lib/minosd") ;;
    *) fail "$name: the volume \"data\" is not a claim or an emptyDir mounted at /var/lib/minosd on the $data pods that need it: $after" ;;
  esac
  all=$("$HELM" template minosd "$chart" --namespace minosd -f "$image" -f "$values")
  # The NetworkPolicy, when there is one, read as YAML (build/chart/netpol):
  # every ingress rule names one port; one rule for the API port, one for the
  # link port where a pod serves the link, and the ops port only for peers
  # that are pod or namespace selectors.
  linkFlag=false; [ "$links" -eq 0 ] || linkFlag=true
  policy=$(cd "$here/../.." && go run -tags devtool ./build/chart/netpol -link="$linkFlag" <<<"$all" 2>&1) ||
    fail "$name: the NetworkPolicy is not what the chart promises: $policy"
  services=$("$HELM" template minosd "$chart" --namespace minosd -f "$image" -f "$values" --show-only templates/service.yaml)
  want=0; [ "$links" -eq 0 ] || want=1
  [ "$(count 'name: minosd-link' "$services")" -eq "$want" ] && [ "$(count 'targetPort: link' "$services")" -eq "$want" ] &&
    [ "$(count 'minosd.io/serves-link: "true"' "$services")" -eq "$want" ] ||
    fail "$name: the Service of the agent link is not there once for pods that serve the link, or is there without them"
  # The chart never carries a secret: it only mounts Secrets that exist.
  [ "$(count 'kind: Secret' "$all")" -eq 0 ] || fail "$name renders a Secret"
  # A disruption budget for each Deployment of more than one pod, and no
  # other: with one pod it would block every drain or allow everything.
  many=$(grep -cE '^[[:space:]]*replicas: ([2-9]|[1-9][0-9]+)$' <<<"$pods" || true)
  [ "$(count 'kind: PodDisruptionBudget' "$all")" -eq "$many" ] ||
    fail "$name renders $(count 'kind: PodDisruptionBudget' "$all") PodDisruptionBudgets for $many Deployments of more than one pod"
  echo "chart-check: $name: lint, kubeconform ($KUBE_VERSIONS) and restricted pods pass; $policy"
done

# Each refused file names, in its first line, a part of the message it must
# be refused with: a refusal for another reason does not count. A second
# line '# flags: <flags>' adds flags to helm template, such as
# --skip-schema-validation for a refusal the templates must make without the
# schema.
for values in "${refused[@]}"; do
  name=$(basename "$values")
  expect=$(sed -n '1s/^# expect: //p' "$values")
  [ -n "$expect" ] || fail "$name has no '# expect: <message>' first line"
  read -r -a flags <<<"$(sed -n '2s/^# flags: //p' "$values")"
  if out=$("$HELM" template minosd "$chart" --namespace minosd ${flags[@]+"${flags[@]}"} -f "$image" -f "$values" 2>&1); then
    fail "$name is accepted; it must be refused with: $expect"
  fi
  grep -qF -- "$expect" <<<"$out" || fail "$name is refused, but not with \"$expect\": $out"
done
echo "chart-check: ${#refused[@]} refused values files are refused with their messages"

"$here/render-test.sh" "$chart"
