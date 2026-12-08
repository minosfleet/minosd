# A machine for make quickstart-test: Ubuntu 24.04 with systemd as PID 1,
# as docs/quickstart.md expects to find it, plus jq for the test's own API
# calls. Everything else the page installs itself. The image's
# policy-rc.d, which keeps packages from starting their services, goes: a
# machine has none.
FROM docker.io/library/ubuntu:noble-20261110@sha256:73b999393d07f2bf65a40373778a44dc9a6d54ad7718d29247d8ff9413c4d6a8

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      systemd systemd-sysv ca-certificates curl jq iproute2 \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /usr/sbin/policy-rc.d

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
