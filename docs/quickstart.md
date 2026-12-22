# Try it on one machine

This page takes one clean Linux machine to a hub with a cluster attached.
Its commands ran in under four minutes when it was checked on Ubuntu
24.04, amd64. On the machine it installs:

- the hub, from the release, under systemd;
- Docker, from Docker's own repository;
- Dex v2.46.1 in Docker, as the identity provider, with one person;
- Caddy (2.11.9 when this page was checked), from its repository, which ends TLS for the hub and for Dex;
- optionally a test Talos cluster in Docker (Talos v1.14.7), to attach.

It is for a first look, not for production: one machine, SQLite, a
provider with one password. For a real install see [install](install.md).

Run every command as root (`sudo -i`), in one shell from step 1 to the
end: later steps use the variables of step 1.

## Before you start

| You need | Why |
|---|---|
| Ubuntu 24.04 or Debian 13, amd64 or arm64, 4 CPUs, 8 GB of memory, 30 GB of disk (2 CPUs and 2 GB without the test cluster) | the hub is small; the test cluster is not |
| A DNS name for the machine | the hub and Dex are served on it, over https |
| The ports below open in the machine's firewall | people, `minosctl` and the agents reach it |
| Outbound HTTPS from the machine to the internet | GitHub and `ghcr.io` (releases, images), Docker's and Caddy's package repositories, `factory.talos.dev`, Sigstore (cosign), Let's Encrypt with a public name |

**The name.** Either an A record at your DNS provider points it at the
machine (Caddy then gets a certificate from Let's Encrypt, nothing else
to do), or the name resolves nowhere: then step 4 makes a certificate of
your own, and your computer needs a hosts entry for the name. Your
browser warns about that certificate once.

**The ports.**

| Port | Open to | What |
|---|---|---|
| 443 | you, and wherever `minosctl` runs | the console, the API and Dex's sign-in, through Caddy |
| 8443 | every cluster you attach | the agents' link; TLS of the hub's own CA, never through a proxy |
| 80 | the internet, with a public name only | Let's Encrypt's check, and the redirect to https |
| 22 | you | SSH |

Only on the machine itself (127.0.0.1), never opened: 8080 (the hub,
behind Caddy), 9090 (health and metrics), 5556 (Dex), 2019 (Caddy's admin
API), and the test cluster's Kubernetes and Talos APIs, which Docker
publishes on random local ports. The agents dial out to 8443; the hub
never connects to a cluster.

## 1. Your values

<!-- make quickstart-test sets the next block -->
```sh
name=minosd.example.com        # the machine's DNS name
ip=203.0.113.10                # the address clusters reach the machine at
email=admin@example.com        # your sign-in name at Dex
v=0.2.0-alpha.20 arch=amd64    # the minosd release; arm64 on Arm
```

## 2. Packages

<!-- make quickstart-test runs the next block -->
```sh
. /etc/os-release
apt-get update
apt-get install -y ca-certificates curl gnupg openssl
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "https://download.docker.com/linux/$ID/gpg" -o /etc/apt/keyrings/docker.asc
echo "deb [signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$ID $VERSION_CODENAME stable" \
  > /etc/apt/sources.list.d/docker.list
curl -fsSL https://dl.cloudsmith.io/public/caddy/stable/gpg.key |
  gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -fsSL https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt \
  > /etc/apt/sources.list.d/caddy-stable.list
apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io caddy
```

## 3. The hub and minosctl

Download the release, check its signature with cosign and its checksums:

<!-- make quickstart-test runs the next block -->
```sh
case $arch in
  amd64) sum=424e2c97d0b45fd7a6b608a87f090f35633f4c23ece5f092d48bba11aaf4bbfa ;;
  arm64) sum=ade83b7aac62e131cacfe96d958948b2150cc9efec46a570a2649b8e27dedad2 ;;
esac
curl -fsSLo /usr/local/bin/cosign "https://github.com/sigstore/cosign/releases/download/v3.1.4/cosign-linux-$arch"
echo "$sum  /usr/local/bin/cosign" | sha256sum -c && chmod 0755 /usr/local/bin/cosign
base=https://github.com/minosfleet/minosd/releases/download/v$v
mkdir -p /root/minosd && cd /root/minosd
curl -fsSLO "$base/minosd_${v}_linux_${arch}.tar.gz"
for p in linux_amd64 linux_arm64 darwin_arm64; do curl -fsSLO "$base/minosctl_${v}_$p.tar.gz"; done
curl -fsSLO "$base/checksums.txt"
curl -fsSLO "$base/checksums.txt.sigstore.json"
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/v$v" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --ignore-missing -c checksums.txt
tar xzf "minosd_${v}_linux_${arch}.tar.gz" minosd
tar xzf "minosctl_${v}_linux_${arch}.tar.gz" minosctl
install -m 0755 minosd minosctl /usr/local/bin/
install -d /usr/local/share/minosd/clients
install -m 0644 minosctl_${v}_*.tar.gz checksums.txt /usr/local/share/minosd/clients/
curl -fsSLO "https://raw.githubusercontent.com/minosfleet/minosd/v$v/deploy/systemd/minosd.service"
```

cosign prints `Verified OK`, sha256sum prints `OK` for the four archives.
The hub serves the `minosctl` archives to step 10.
`minosd --version` and `minosctl version` print `v$v`.

## 4. The certificate

**With a public name,** Caddy gets the certificate itself. Set:

```sh
tls=""
```

**Without one,** make a certificate for ten years, trust it in the hub,
and let the name point at the machine itself:

<!-- make quickstart-test runs the next block -->
```sh
install -d -m 0755 /etc/minosd-tls
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 \
  -subj "/CN=$name" -addext "subjectAltName=DNS:$name" \
  -keyout /etc/minosd-tls/tls.key -out /etc/minosd-tls/tls.crt
chgrp caddy /etc/minosd-tls/tls.key && chmod 0640 /etc/minosd-tls/tls.key
grep -q " $name\$" /etc/hosts || echo "127.0.0.1 $name" >> /etc/hosts
tls="tls /etc/minosd-tls/tls.crt /etc/minosd-tls/tls.key"
```

**On your own computer** the name must point at the machine too, or the
browser cannot open the console. Add a line with the machine's address
and the name to its hosts file. On macOS or Linux:

```sh
echo "203.0.113.10 minosd.example.com" | sudo tee -a /etc/hosts
```

On Windows, as administrator, add the same line to
`C:\Windows\System32\drivers\etc\hosts`. Do the same on every computer
that opens the console or runs `minosctl` against this hub.

## 5. Dex

One person, `$email`, with a password you choose, and the hub as its one
client. The client secret is made here and given to both.

<!-- make quickstart-test runs the next block -->
```sh
read -rsp "A password for $email: " password; echo
hash=$(printf '%s\n' "$password" | caddy hash-password)
unset password
install -d -m 0755 /etc/dex
install -d -m 0750 /etc/minosd
umask 077
openssl rand -hex 32 > /etc/minosd/oidc-client-secret
printf 'MINOSD_DEX_CLIENT_SECRET=%s\n' "$(cat /etc/minosd/oidc-client-secret)" > /etc/dex/env
umask 022
cat > /etc/dex/config.yaml <<EOF
issuer: https://$name/dex
storage:
  type: sqlite3
  config:
    file: /var/dex/dex.db
web:
  http: 0.0.0.0:5556
oauth2:
  skipApprovalScreen: true
enablePasswordDB: true
staticPasswords:
  - email: $email
    username: admin
    userID: admin
    hash: "$hash"
staticClients:
  - id: minosd
    name: minosd
    secretEnv: MINOSD_DEX_CLIENT_SECRET
    redirectURIs: ["https://$name/auth/callback"]
    postLogoutRedirectURIs: ["https://$name/"]
EOF
docker run -d --name dex --restart unless-stopped \
  -p 127.0.0.1:5556:5556 --env-file /etc/dex/env -e DEX_SESSIONS_ENABLED=true \
  -v /etc/dex/config.yaml:/etc/dex/config.yaml:ro -v dex:/var/dex \
  ghcr.io/dexidp/dex:v2.46.1@sha256:65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab \
  dex serve /etc/dex/config.yaml
```

`docker logs dex` ends with `listening on` and the address `0.0.0.0:5556`.

## 6. Caddy

<!-- make quickstart-test runs the next block -->
```sh
cat > /etc/caddy/Caddyfile <<EOF
$name {
	$tls
	header Strict-Transport-Security "max-age=31536000"
	handle /dex/* {
		reverse_proxy 127.0.0.1:5556
	}
	handle {
		reverse_proxy 127.0.0.1:8080
	}
}
EOF
systemctl reload caddy
curl -fsS --retry 10 --retry-delay 1 "https://$name/dex/.well-known/openid-configuration" ${tls:+--cacert /etc/minosd-tls/tls.crt} | head -c 80; echo
```

The last command prints the start of Dex's discovery document,
`{"issuer":"https://minosd.example.com/dex",`.

## 7. Start the hub

`bootstrap-admin-subject` is the subject Dex gives the person with user id `admin`: that person is
admin of the whole fleet.

<!-- make quickstart-test runs the next block -->
```sh
useradd --system --user-group --no-create-home \
  --home-dir /var/lib/minosd --shell /usr/sbin/nologin minosd
chgrp minosd /etc/minosd /etc/minosd/oidc-client-secret
chmod 0640 /etc/minosd/oidc-client-secret
if [ -n "$tls" ]; then
  pin="sha256//$(openssl x509 -in /etc/minosd-tls/tls.crt -pubkey -noout |
    openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64)"
  trust="\"public-tls-pin\": \"$pin\", \"oidc-ca-file\": \"/etc/minosd/tls.crt\","
  install -m 0644 /etc/minosd-tls/tls.crt /etc/minosd/tls.crt
else
  trust='"public-tls-trusted": "true",'
fi
cat > /etc/minosd/minosd.json <<EOF
{
  "listen": "127.0.0.1:8080",
  "ops-listen": "127.0.0.1:9090",
  "public-url": "https://$name",
  $trust
  "trusted-proxies": "127.0.0.1,::1",
  "oidc-issuer": "https://$name/dex",
  "oidc-client-id": "minosd",
  "oidc-client-secret-file": "/etc/minosd/oidc-client-secret",
  "store-path": "/var/lib/minosd/minosd.db",
  "clients-dir": "/usr/local/share/minosd/clients",
  "link-listen": ":8443",
  "link-public-address": "$ip:8443",
  "link-ca-cert-file": "/var/lib/minosd/link-ca.crt",
  "link-ca-key-file": "/var/lib/minosd/link-ca.key",
  "bootstrap-admin-subject": "CgVhZG1pbhIFbG9jYWw"
}
EOF
chgrp minosd /etc/minosd/minosd.json && chmod 0640 /etc/minosd/minosd.json
install -m 0644 /root/minosd/minosd.service /etc/systemd/system/minosd.service
systemctl daemon-reload
systemctl enable --now minosd
timeout 60 sh -c 'until curl -fs http://127.0.0.1:9090/readyz; do sleep 1; done'; echo
```

The last command prints `ok`. `journalctl -u minosd` is the hub's log;
its line `a new link CA was created` gives the fingerprint agents will
check (at a later start, unless the log level is `warn`: `the link CA was
loaded`).

## 8. Sign in

Open `https://minosd.example.com/` (your name) in a browser; without a
public name, after the hosts entry of step 4, and accept the certificate
warning once. Sign in
as `$email` with your password. The console opens on the Overview; the
top bar names you and says `admin · all clusters`.

## 9. A test cluster (optional)

Skip this when you attach a cluster of your own. It makes a Talos cluster
of one control plane and one worker in Docker, on this machine:

<!-- make quickstart-test runs the next block -->
```sh
cd /root/minosd
t=https://github.com/siderolabs/talos/releases/download/v1.14.7
curl -fsSLO "$t/talosctl-linux-$arch"
curl -fsSLO "$t/sha256sum.txt"
sha256sum --ignore-missing -c sha256sum.txt
install -m 0755 "talosctl-linux-$arch" /usr/local/bin/talosctl
talosctl cluster create docker --name quickstart --workers 1
```

It waits until the cluster is healthy, then lists its two nodes,
`10.5.0.2` and `10.5.0.3`. The cluster's
files are `/root/.talos/config` (context `quickstart`) and
`/root/.kube/config` (context `admin@quickstart`).

Talos in Docker runs and can be observed and configured, but cannot be
upgraded: upgrades need Talos on a real or virtual machine.

## 10. Attach

In the console, **Clusters**, **Attach cluster**: pick its Talos version,
give it a name, **Next**. The panel shows one line with the link inside
(it works once). Run it on this machine: it takes `minosctl` from the
hub, asks for the files and contexts of step 9 and for the mode, prints
its plan and applies the agent after your `y`.

Without `clients-dir` (step 7) the hub carries no minosctl: the panel
gives no line and shows minosctl's command with flags instead.

The panel then ticks its six steps; within a minute the cluster shows
its machines, versions and health. [Attach](attach.md) says what was
added to the cluster and how to take it out again.

## Remove it

<!-- make quickstart-test runs the next block -->
```sh
talosctl cluster destroy --name quickstart || true
systemctl disable --now minosd
docker rm -f dex && docker volume rm dex
rm -rf /etc/minosd /etc/dex /etc/minosd-tls /var/lib/minosd /root/minosd \
  /etc/systemd/system/minosd.service /usr/local/bin/minosd /usr/local/bin/minosctl \
  /usr/local/share/minosd
userdel minosd
```

A cluster of your own: run `minosctl detach` first ([attach](attach.md)).

## What this install does not do

- No backup: the store is `/var/lib/minosd/minosd.db` (see
  [install](install.md) for an online backup).
- One person, no groups: add people and groups to Dex, or use your own
  provider ([install](install.md), "Set up sign-in").
- No high availability; for that, the chart with PostgreSQL.
- The test cluster cannot be upgraded through the hub.
