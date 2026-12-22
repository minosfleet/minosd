#!/usr/bin/env bash
# What the chart renders for given values, NOTES.txt included (part of
# make chart-check, which runs it after check.sh's own checks).
#
#   build/chart/render-test.sh <chart directory>
#
# Each case renders the chart with render-test-values.yaml (what an install
# of a release sets) and a few --set flags, then asserts on lines of the
# output. helm template does not print NOTES.txt, so the notes are rendered
# from a copy of the chart in a temporary directory, where a ConfigMap
# template carries them as one value: the copy changes nothing else.
#
# Takes HELM from the environment. Runs every case and fails at the end with
# the list of the cases that failed.
set -euo pipefail

chart=${1:?usage: $0 <chart directory>}
: "${HELM:?}"
here=$(cd "$(dirname "$0")" && pwd)
base=$here/render-test-values.yaml

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R "$chart" "$work/chart"
{
  echo '{{- define "minosd.renderTest.notes" -}}'
  cat "$chart/templates/NOTES.txt"
  echo '{{- end -}}'
} > "$work/chart/templates/_render_test_notes.tpl"
cat > "$work/chart/templates/render-test-notes.yaml" <<'EOF'
apiVersion: v1
kind: ConfigMap
metadata:
  name: render-test-notes
data:
  notes: |
    {{- include "minosd.renderTest.notes" . | nindent 4 }}
EOF

# The same chart under a release's version, as images.sh packages it.
cp -R "$chart" "$work/release"
sed -i.orig 's/^version: .*/version: 1.0.0/' "$work/release/Chart.yaml" && rm -f "$work/release/Chart.yaml.orig"
grep -qx 'version: 1.0.0' "$work/release/Chart.yaml" || { echo "render-test: cannot set the version of the copy" >&2; exit 1; }

failed=()
case_name=""
out=""
ok=true

# begin NAME: start a case.
begin() { case_name=$1; ok=true; }
bad() { ok=false; echo "render-test: $case_name: $*" >&2; }
end() { if $ok; then echo "render-test: ok: $case_name"; else failed+=("$case_name"); fi; }

# render TEMPLATE [helm flags]: the template rendered with the base values.
render() {
  local t=$1; shift
  out=$("$HELM" template minosd "$chart" --namespace minosd -f "$base" --show-only "$t" "$@" 2>&1) ||
    bad "helm template failed: $(head -3 <<<"$out")"
}
# notes [helm flags]: NOTES.txt rendered with the base values, as text.
notes() {
  out=$("$HELM" template minosd "$work/chart" --namespace minosd -f "$base" \
    --show-only templates/render-test-notes.yaml "$@" 2>&1) || { bad "helm template failed: $(head -3 <<<"$out")"; return; }
  out=$(sed -n '/^  notes: |/,$p' <<<"$out" | sed '1d; s/^    //')
}
# refused PATTERN [helm flags]: the whole chart is refused with a message
# that matches the extended regular expression.
refused() {
  local p=$1; shift
  if out=$("$HELM" template minosd "$chart" --namespace minosd -f "$base" "$@" 2>&1); then
    bad "rendered; it must be refused with /$p/"
  elif ! grep -qE -- "$p" <<<"$out"; then
    bad "refused, but not with /$p/: $(head -2 <<<"$out")"
  fi
}
# has N LINE: LINE (leading spaces aside) is in the output exactly N times.
has() {
  local got
  got=$(grep -cxF -- "$2" <<<"$(sed 's/^[[:space:]]*//' <<<"$out")" || true)
  [ "$got" -eq "$1" ] || bad "\"$2\" appears $got times, expected $1"
}
# matches REGEX / lacks REGEX: an extended regular expression on the output.
matches() { grep -qE -- "$1" <<<"$out" || bad "nothing matches /$1/"; }
lacks() { ! grep -qE -- "$1" <<<"$out" || bad "/$1/ matches: $(grep -E -- "$1" <<<"$out" | head -1)"; }

hub=ghcr.io/minosfleet/minosd@sha256:1111111111111111111111111111111111111111111111111111111111111111
agent=ghcr.io/minosfleet/minosd-agent:v1.0.0@sha256:2222222222222222222222222222222222222222222222222222222222222222
manage=ghcr.io/minosfleet/minosd-agent-manage:v1.0.0@sha256:3333333333333333333333333333333333333333333333333333333333333333

# The hub's image only by digest.
begin "refuses to render without image.digest, naming the value and the fix"
refused 'minosd: image\.digest is empty, .*set image\.digest to sha256:<64 hex>.*image\.allowTagOnly: true' --set image.digest=
end
begin "runs the image by its digest and ignores the tag"
render templates/deployment.yaml --set image.tag=moved
has 1 "image: \"$hub\""
end
begin "runs repository:tag without a digest only with image.allowTagOnly (local development)"
render templates/deployment.yaml --set image.digest= --set image.allowTagOnly=true --set image.tag=dev
has 1 'image: "ghcr.io/minosfleet/minosd:dev"'
end
begin "refuses image.allowTagOnly in a release's chart, also when an upgrade with --reuse-values carries it over"
if out=$("$HELM" template minosd "$work/release" --namespace minosd -f "$base" --set image.digest= --set image.allowTagOnly=true 2>&1); then
  bad "a chart of version 1.0.0 renders by tag"
elif ! grep -qF 'minosd: image.allowTagOnly is true and image.digest is empty, but this is the chart 1.0.0 of a release' <<<"$out"; then
  bad "refused, but not as a release's chart: $(head -1 <<<"$out")"
fi
end
begin "names no agent image by default: the hub hands out its own release's"
render templates/deployment.yaml
lacks 'MINOSD_AGENT_IMAGE'
lacks 'MINOSD_AGENT_MANAGE_IMAGE'
lacks 'MINOSD_AGENT_REGISTRY'
end
begin "hands the agent images that override to the hub as they are, by digest"
render templates/deployment.yaml --set hub.agentImage="$agent" --set hub.agentManageImage="$manage"
has 1 "value: \"$agent\""
has 1 "value: \"$manage\""
end
begin "hands a mirror of the release's registry to the hub"
render templates/deployment.yaml --set hub.agentRegistry=mirror.example:5000/minosfleet
has 1 '- name: MINOSD_AGENT_REGISTRY'
has 1 'value: "mirror.example:5000/minosfleet"'
end
begin "refuses a mirror that is not a registry and a path"
refused 'minosd: hub\.agentRegistry "https://mirror\.example/x" is not a registry and a path' --set hub.agentRegistry=https://mirror.example/x --skip-schema-validation
end

# The Talos versions of the upgrade wizard: the factory as a flag (an empty
# environment value would mean "not given"), a list from a ConfigMap as a
# mounted directory (a subPath is never updated).
begin "hands the hub the image factory as a flag, the hub's own default unless changed"
render templates/deployment.yaml
has 1 '- "--talos-factory-url=https://factory.talos.dev"'
lacks 'MINOSD_TALOS_VERSIONS_FILE|talos-versions'
end
begin "an empty factoryURL is a flag with no value: no list from a factory"
render templates/deployment.yaml --set hub.talos.factoryURL=
has 1 '- "--talos-factory-url="'
end
begin "a list of versions from a ConfigMap, mounted as a directory and read as a file"
render templates/deployment.yaml --set hub.talos.versionsConfigMap.name=talos-versions --set hub.talos.versionsConfigMap.key=list.json
has 1 '- name: MINOSD_TALOS_VERSIONS_FILE'
has 1 'value: /etc/minosd/talos-versions/versions.json'
has 1 'mountPath: /etc/minosd/talos-versions'
has 1 'name: talos-versions'
has 1 '- key: list.json'
has 1 'path: versions.json'
lacks '^[[:space:]]*subPath:'
end
begin "refuses a factory that is not an https address"
refused 'factoryURL' --set hub.talos.factoryURL=http://factory.example.com
end

# The pod is "restricted" and the hub gets no Kubernetes token; check.sh
# counts the lines every values file must render, these are the rest.
begin "runs as 65532:65532, keeps three old revisions, and every probe waits 2 s, not the default 1 s"
render templates/deployment.yaml
has 1 'runAsUser: 65532'
has 1 'runAsGroup: 65532'
has 1 'revisionHistoryLimit: 3'
has 1 'replicas: 1'
has 3 'timeoutSeconds: 2'
lacks 'timeoutSeconds: 1$'
end
begin "creates its service account without a token: the hub never calls the Kubernetes API"
render templates/serviceaccount.yaml
has 1 'automountServiceAccountToken: false'
end

# NOTES.txt.
begin "notes: the version, the hub's image by digest, and no warning for a release's values"
notes
matches '^minosd 0\.0\.0-dev \(chart 0\.0\.0-dev\), release minosd in namespace minosd\.$'
has 1 "hub image   $hub"
lacks 'WARNING'
end
begin "notes: the commands that show the hub is ready and the digest that runs"
notes
has 1 'kubectl -n minosd rollout status deployment/minosd --timeout=3m'
has 1 'kubectl -n minosd get pods -l app.kubernetes.io/instance=minosd'
matches "kubectl -n minosd get pods -l app\.kubernetes\.io/instance=minosd -o jsonpath='\{\.items\[\*\]\.status\.containerStatuses\[\*\]\.imageID\}'"
end
begin "notes: the console without an Ingress, plain HTTP without the hub's own TLS, and the link"
notes
has 1 'https://minosd.example.com (the console; the API under /api/v1alpha1)'
has 1 'kubectl -n minosd port-forward svc/minosd 8080:8080'
matches 'the hub speaks plain HTTP \(hub\.tls\.existingSecret is empty\)'
matches 'Agents dial minosd-link\.example\.com:8443: publish the Service minosd-link \(type ClusterIP, port 8443\)'
end
begin "notes: the role api alone names no link Service"
notes --set roles.all.enabled=false --set roles.api.enabled=true
has 1 'kubectl -n minosd port-forward svc/minosd 8080:8080'
lacks 'Service minosd-link'
matches 'No role of this release serves the agent link'
has 1 'Attach links made here name minosd-link.example.com:8443 as the address agents dial: it must lead to that gateway.'
has 1 'kubectl -n minosd rollout status deployment/minosd-api --timeout=3m'
end
begin "notes: the role gateway alone names no API Service and no port-forward to it"
notes --set roles.all.enabled=false --set roles.gateway.enabled=true
lacks 'port-forward'
lacks 'Attach links made here'
lacks 'Service minosd,'
matches 'No role of this release serves the API'
matches 'publish the Service minosd-link'
has 1 'kubectl -n minosd rollout status deployment/minosd-gateway --timeout=3m'
end
begin "notes: the TLS Secret when the hub serves TLS itself"
notes --set hub.tls.existingSecret=minosd-tls
matches 'the hub serves TLS itself with the Secret minosd-tls\.$'
lacks 'plain HTTP'
end
begin "notes: where attach --link fetches from, and where --hub-ca-file comes from"
notes
matches '`minosctl attach --link` fetches the link from https://minosd\.example\.com too: run it where that$'
matches 'address reaches the hub \(it honours HTTPS_PROXY\)'
matches '`minosctl link-ca --out ca\.pem` saves the link CA certificate --hub-ca-file takes\.$'
end
begin "notes: the role gateway alone says nothing of attach --link"
notes --set roles.all.enabled=false --set roles.gateway.enabled=true
lacks 'attach --link'
end
begin "notes: a hint at the scope groups when the scopes lack it, none when they have it"
notes
matches 'hub\.oidc\.scopes does not ask for "groups": some providers \(Dex\) send groups only with$'
notes --set 'hub.oidc.scopes={profile,email,groups}'
lacks 'does not ask for "groups"'
end
begin "notes: a public client and no bootstrap admin"
notes
has 1 'client      minosd, public: no client secret'
matches '^  bootstrap   none: '
end
begin "notes: a confidential client by its Secret's name and key only, and a bootstrap admin to remove"
notes --set hub.oidc.clientSecret.existingSecret=minosd-oidc --set-string hub.bootstrapAdminSubject=248289761001
has 1 'client      minosd, confidential: the secret is read from the Secret minosd-oidc, key client-secret'
has 1 'bootstrap   the subject "248289761001" is admin of the whole fleet without a role binding.'
has 1 'Make the role bindings, then remove hub.bootstrapAdminSubject (docs/install.md, "The first admin").'
end
begin "notes: the agent images handed to clusters, how to verify a release, how to upgrade"
notes
has 1 "attach      the hub's own: ghcr.io/minosfleet/minosd-agent at the hub's version, its signature checked by the hub"
has 1 "manage      the hub's own: ghcr.io/minosfleet/minosd-agent-manage at the hub's version, its signature checked by the hub"
lacks 'Clear hub\.agentImage'
matches 'https://github\.com/minosfleet/minosd/blob/main/docs/release\.md#verifying-a-release'
matches '^Upgrade with --reset-then-reuse-values'
end
begin "notes: a warning that a tag can move, with image.allowTagOnly"
notes --set image.digest= --set image.allowTagOnly=true
has 1 'hub image   ghcr.io/minosfleet/minosd:0.0.0-dev   (by tag, not by digest)'
matches '^WARNING: the hub runs the tag ghcr\.io/minosfleet/minosd:0\.0\.0-dev \(image\.allowTagOnly\)'
end
begin "notes: the claim, kept on uninstall"
notes
has 1 'store       SQLite on the claim minosd-data, kept on uninstall'
end
begin "notes: a warning that the hub's data goes with the pod without persistence"
notes --set persistence.enabled=false
has 1 'store       SQLite on an emptyDir, lost with the pod'
matches '^WARNING: persistence\.enabled is false'
end
begin "notes: the images that override, and how to go back to the release's own"
notes --set hub.agentImage="$agent" --set hub.agentManageImage="$manage"
has 1 "attach      $agent"
has 1 "manage      $manage"
matches 'Clear hub\.agentImage and hub\.agentManageImage to hand out the images of this release\.$'
end
begin "notes: a mirror of the release's registry"
notes --set hub.agentRegistry=mirror.example/minosfleet
has 1 "attach      the hub's own: mirror.example/minosfleet/minosd-agent at the hub's version, its signature checked by the hub"
end
begin "notes: a warning that attach links need a way to trust the hub's certificate"
notes --set hub.publicTLSTrusted=false
matches '^WARNING: attach links need a way for a machine to trust the certificate at https://minosd\.example\.com:'
end
begin "notes: no such warning when the hub reads its pin from its own TLS Secret"
notes --set hub.publicTLSTrusted=false --set hub.tls.existingSecret=minosd-tls
lacks 'WARNING'
end

# The store in PostgreSQL (render-test-postgres.yaml).
pg=(-f "$here/render-test-postgres.yaml")
# devtool NAME [flags]: a development command of build/chart, on standard
# input, from the module's root.
devtool() { local n=$1; shift; (cd "$here/../.." && go run -tags devtool "./build/chart/$n" "$@"); }
# dsn [helm flags]: the connection string in the ConfigMap, as the text of
# the file the hub reads.
dsn() {
  render templates/store-configmap.yaml "$@"
  out=$(sed -n 's/^  dsn: //p' <<<"$out" | devtool json-string 2>&1) || bad "the dsn is not one JSON string: $out"
}
begin "postgres: the connection string is quoted as libpq reads it, with no password and no user from the Secret"
dsn "${pg[@]}"
has 1 "host='minosd-db-rw.databases.svc' port='5432' dbname='it\\'s a \\\\db' sslmode='verify-full' sslrootcert='/etc/minosd/store-ca/ca.crt' application_name='my hub\\'s \\\\ name' connect_timeout='10'"
lacks 'password|user='
# pgx, as the hub uses it, reads back what the values said.
out=$(devtool dsn -rootcert /etc/minosd/store-ca/ca.crt <<<"$out" 2>&1) || bad "pgx does not read it: $out"
has 1 'host="minosd-db-rw.databases.svc"'
has 1 'port=5432'
has 1 "database=\"it's a \\\\db\""
has 1 'sslrootcert=true'
has 1 "param application_name=\"my hub's \\\\ name\""
has 1 'tls=on servername="minosd-db-rw.databases.svc" verify=true'
end
begin "postgres: refuses the parameters of libpq that pgx would send to the server"
unknown="keepalives keepalives_idle keepalives_interval keepalives_count fallback_application_name load_balance_hosts requirepeer replication gssencmode gsslib gssdelegation sslcompression sslcrl sslcrldir sslkeylogfile ssl_min_protocol_version ssl_max_protocol_version scram_client_key scram_server_key oauth_issuer oauth_client_id oauth_client_secret oauth_scope"
for p in $unknown; do
  refused "minosd: store\.postgres\.params\.$p is refused: the hub's driver" "${pg[@]}" --set-string "store.postgres.params.$p=1"
done
# pgx does send each of them: one it learns to act on need not be refused.
out=$(devtool dsn <<<"host='db' sslmode='disable'$(printf " %s='1'" $unknown)" 2>&1) || bad "pgx does not read them: $out"
for p in $unknown; do has 1 "param $p=\"1\""; done
# What pgx acts on, and a setting of the server's session, still pass.
render templates/store-configmap.yaml "${pg[@]}" --set-string store.postgres.params.channel_binding=require --set-string store.postgres.params.statement_timeout=30s
matches "channel_binding='require'"
matches "statement_timeout='30s'"
end
begin "postgres: the user from values goes into the string when the Secret has no user key"
dsn "${pg[@]}" --set store.postgres.existingSecret.userKey= --set store.postgres.user=hub
matches " user='hub' "
end
begin "postgres: only the Secret's password and user keys are mounted, readable by the group only"
render templates/deployment.yaml "${pg[@]}"
has 3 'secretName: minosd-db-app'
has 3 '- key: password'
has 3 '- key: username'
has 3 'path: user'
has 6 'defaultMode: 0440'
has 3 'value: /etc/minosd/store/dsn'
has 3 'value: /run/secrets/minosd/store/password'
has 3 'value: /run/secrets/minosd/store/user'
lacks 'MINOSD_STORE_PATH'
end
begin "postgres: the CA's one key from a Secret, never the CA's key; or from a ConfigMap"
render templates/deployment.yaml "${pg[@]}"
has 3 'secretName: minosd-db-ca'
has 3 '- key: ca.crt'
lacks '- key: ca\.key'
render templates/deployment.yaml "${pg[@]}" --set store.postgres.ca.secret.name= --set store.postgres.ca.configMap.name=db-ca --set store.postgres.ca.configMap.key=root.pem
has 3 '- key: root.pem'
lacks 'secretName: minosd-db-ca'
end
begin "postgres: the data volume only on the pod that serves the link; no claim for a release without it"
render templates/deployment.yaml "${pg[@]}"
has 1 'mountPath: /var/lib/minosd'
has 1 'claimName: minosd-data'
out=$("$HELM" template minosd "$chart" --namespace minosd -f "$base" "${pg[@]}" --set roles.gateway.enabled=false 2>&1) ||
  bad "helm template failed: $(head -3 <<<"$out")"
lacks 'kind: PersistentVolumeClaim'
lacks 'mountPath: /var/lib/minosd'
end
begin "postgres: every pod carries the checksum of the connection string, which follows it"
render templates/deployment.yaml "${pg[@]}"
sum=$(grep -E '^ *checksum/store: [0-9a-f]{64}$' <<<"$out" | sort -u)
{ [ "$(wc -l <<<"$sum")" -eq 1 ] && [ "$(grep -c 'checksum/store:' <<<"$out")" -eq 3 ]; } ||
  bad "not one checksum on the three Deployments: $sum"
render templates/deployment.yaml "${pg[@]}" --set store.postgres.port=5433
! grep -qF -- "$sum" <<<"$out" || bad "the checksum did not change with the port"
end
begin "postgres: the API pods carry the address agents reach the link at, for attach links; the worker does not"
render templates/deployment.yaml "${pg[@]}"
has 2 '- name: MINOSD_LINK_PUBLIC_ADDRESS'
has 2 'value: "minosd-link.example.com:8443"'
api=$(awk '/^kind: Deployment/ { d = "" } { d = d $0 "\n" } /- --role=api$/ { a = 1 } /^---/ && a { print d; a = 0 } END { if (a) print d }' <<<"$out")
grep -qF -- '- name: MINOSD_LINK_PUBLIC_ADDRESS' <<<"$api" || bad "the Deployment of the role api has no MINOSD_LINK_PUBLIC_ADDRESS"
render templates/deployment.yaml "${pg[@]}" --set roles.gateway.enabled=false
has 1 '- name: MINOSD_LINK_PUBLIC_ADDRESS'
has 0 '- name: MINOSD_LINK_LISTEN'
end
begin "postgres: the network policy lets the hub out to the store's port"
render templates/networkpolicy.yaml "${pg[@]}" --set store.postgres.port=6432
has 1 'port: 6432'
end
begin "sqlite: the file on the data volume, no connection string"
render templates/deployment.yaml
has 1 'value: /var/lib/minosd/minosd.db'
lacks 'MINOSD_STORE_DSN_FILE|checksum/store'
end
begin "notes: PostgreSQL, where the password comes from, the restart after it changes, and no move from SQLite"
notes "${pg[@]}"
has 1 "store       PostgreSQL at minosd-db-rw.databases.svc:5432, database it's a \\db, sslmode verify-full"
has 1 'user from the Secret minosd-db-app, key username; password from the Secret minosd-db-app, key password'
has 1 'kubectl -n minosd rollout restart deployment/minosd-api'
has 1 'kubectl -n minosd rollout restart deployment/minosd-gateway'
has 1 'Moving the data of a SQLite store into PostgreSQL is not offered.'
has 1 'link CA     on the claim minosd-data, kept on uninstall'
lacks 'WARNING'
end
begin "notes: a warning when the database server's certificate is not checked"
notes "${pg[@]}" --set store.postgres.sslMode=require
matches '^WARNING: store\.postgres\.sslMode is require: the hub does not check the database server'
end

if [ ${#failed[@]} -gt 0 ]; then
  echo "render-test: ${#failed[@]} cases failed:" >&2
  printf '  %s\n' "${failed[@]}" >&2
  exit 1
fi
echo "render-test: all cases pass"
