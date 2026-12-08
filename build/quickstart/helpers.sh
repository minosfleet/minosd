# The steps of make quickstart-test that docs/quickstart.md leaves to a
# person: sourced by the script build/quickstart/test.sh runs on the
# machine, between the page's blocks. They read the page's variables
# (name, email, tls) and QS_PASSWORD.

qs_step() { echo "quickstart-test: step: $1"; }
qs_fail() { echo "quickstart-test: FAIL: $*" >&2; exit 1; }

# curl as a browser of the console would: the hub's certificate, one
# cookie jar.
qs_curl() { curl -fsS --cacert /etc/minosd-tls/tls.crt -c /root/qs/jar -b /root/qs/jar "$@"; }

# Sign in at the hub through Dex's password form, and check the person is
# admin of the fleet (bootstrap-admin-subject is the page's Dex subject).
qs_signin() {
  qs_step "sign in"
  local page action me
  page=$(qs_curl -L "https://$name/auth/login") || qs_fail "GET /auth/login did not reach Dex's form"
  action=$(printf '%s' "$page" | grep -o 'action="[^"]*"' | head -n 1 | sed 's/^action="//; s/"$//; s/&amp;/\&/g')
  [ -n "$action" ] || qs_fail "Dex's page has no form"
  case $action in /*) action="https://$name$action" ;; esac
  qs_curl -L -o /dev/null --data-urlencode "login=$email" --data-urlencode "password=$QS_PASSWORD" "$action" ||
    qs_fail "the sign-in at Dex did not end at the hub"
  me=$(qs_curl "https://$name/api/v1alpha1/me") || qs_fail "GET /me after the sign-in"
  echo "$me" | jq -e '.kind == "user" and any(.grants[]; .role == "admin" and .scope == "fleet")' >/dev/null ||
    qs_fail "the signed-in person is not admin of the fleet: $me"
  echo "quickstart-test: signed in as $(echo "$me" | jq -r .person.email), admin of the fleet"
}

# What the console's Attach cluster panel does, through the API, then the
# minosctl command it shows; then wait for the agent's reports.
qs_attach() {
  qs_step "attach"
  local id pin want state machines
  id=$(qs_curl -X POST -H 'Content-Type: application/json' -d '{"name":"quickstart"}' \
    "https://$name/api/v1alpha1/clusters" | jq -r .id)
  [[ $id == cl-* ]] || qs_fail "no cluster was made: '$id'"
  (umask 077 && qs_curl -X POST -H 'Content-Type: application/json' -d '{}' \
    "https://$name/api/v1alpha1/clusters/$id/attach-links" > /root/qs/link.json &&
    jq -r .secretUrl /root/qs/link.json > /root/qs/link)
  pin=$(jq -r .fetchTrust.pin /root/qs/link.json)
  want="sha256//$(openssl x509 -in /etc/minosd-tls/tls.crt -pubkey -noout |
    openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64)"
  [ "$pin" = "$want" ] || qs_fail "the link's pin $pin is not the certificate's $want"
  minosctl attach --link-file /root/qs/link --pin "$pin" --cluster-id "$id" \
    --kubeconfig /root/.kube/config --kube-context admin@quickstart \
    --talosconfig /root/.talos/config --talos-context quickstart --yes
  rm -f /root/qs/link /root/qs/link.json
  for _ in $(seq 60); do
    state=$(qs_curl "https://$name/api/v1alpha1/clusters/$id" | jq -r .attachment.state)
    machines=$(qs_curl "https://$name/api/v1alpha1/clusters/$id/machines" | jq '.items | length')
    [ "$state" = connected ] && [ "$machines" = 2 ] && break
    sleep 5
  done
  [ "$state" = connected ] && [ "$machines" = 2 ] ||
    qs_fail "after 5 min the cluster is '$state' with $machines machines, not connected with 2"
  echo "quickstart-test: attached: connected, 2 machines"
}

# After "Remove it": nothing of the page runs any more.
qs_gone() {
  qs_step "gone"
  ! systemctl is-active --quiet minosd || qs_fail "the hub still runs"
  [ -z "$(docker ps -aq)" ] || qs_fail "containers are left: $(docker ps -a --format '{{.Names}}' | tr '\n' ' ')"
  [ ! -e /var/lib/minosd ] && [ ! -e /usr/local/bin/minosd ] || qs_fail "the hub's files are left"
  echo "quickstart-test: removed"
}
