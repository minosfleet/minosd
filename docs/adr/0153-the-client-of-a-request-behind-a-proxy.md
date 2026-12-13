# 0153. The client of a request behind a proxy

Date: 2026-12-13

## Context

The hub serves plain HTTP behind a proxy that ends TLS, as the install
guide sets it up. The audit log, sign-in entries and the limit on fetches
of attach links named the address that connected: the proxy's, for every
person. The hub believed no forwarded header, so a client could not choose
its own address either.

## Decision

- A setting `trusted-proxies` lists addresses and CIDR ranges. Empty, the
  default, believes no header.
- When the address that connected is a listed proxy, `X-Forwarded-For` is
  read from its end, each listed proxy's entry skipped; the first address
  no listed proxy has is the client's. What a client writes itself is to
  the left of that and never read.
- An entry that is not a plain address (with a port, or a bracketed
  IPv6) stops the reading at the last proxy read.
- Every address of a listed range is believed. An IPv4 address written as
  IPv6 is read as IPv4 first; a range wider than /8 for IPv4 or /32 for
  IPv6 is refused at start, without repeating the entry.
- Only `X-Forwarded-For` is read, not `Forwarded`: the proxies of the
  guides (Caddy, nginx, ingress controllers) send it.
- The one-machine configuration of the release lists `127.0.0.1` and `::1`,
  where its proxy runs; the chart lists nothing by default.

## Consequences

- Audit entries, sign-ins and sign-outs, and the limit per address on
  attach links name the client behind a listed proxy.
- A proxy listed that passes a client's header on unchanged lets that
  client name any address: list only proxies that set the header.
- Any host inside a listed range can name any client. List only addresses
  nothing but the proxy holds; in Kubernetes, a pod CIDR is not that
  unless the API port admits only the ingress controller.
