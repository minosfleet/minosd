# Kubernetes schemas

The JSON files here are copies, byte for byte, of the schemas that
`yannh/kubernetes-json-schema` publishes for each Kubernetes version, at the
commit the Makefile names (`KUBE_SCHEMAS_COMMIT`). They are under the Apache
License 2.0; the project's notice is in `LICENSE` next to them.

`make chart-check` validates what the chart renders against them, and is red
when a file differs from `SHA256SUMS`. They are never edited: `make
chart-schemas` fetches them anew.
