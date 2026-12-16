# Releases

## What a release holds

| What | Where |
|---|---|
| the hub, `minosd` | `minosd_<version>_<os>_<arch>.tar.gz` for `linux_amd64`, `linux_arm64`, `darwin_arm64`; image `ghcr.io/minosfleet/minosd:vX.Y.Z`, which also carries the three `minosctl` archives |
| the client, `minosctl` | `minosctl_<version>_<os>_<arch>.tar.gz`, same three platforms |
| the attach line's script | `attach.sh`, holding the sums of the three `minosctl` archives |
| the agent, observe mode | image `ghcr.io/minosfleet/minosd-agent:vX.Y.Z` (no code that changes a machine) |
| the agent, manage mode | image `ghcr.io/minosfleet/minosd-agent-manage:vX.Y.Z` |
| the Helm chart | `oci://ghcr.io/minosfleet/charts/minosd`, version `X.Y.Z` |
| checksums and SBOMs | `checksums.txt`, its signature `checksums.txt.sigstore.json`, an SPDX SBOM per archive |

Images are for `linux/amd64` and `linux/arm64`. The chart names the hub's
image by digest. The hub hands out the agent images of its own version and
checks their signatures itself. It serves the `minosctl` archives of its
release at `/clients/`; the release workflow builds them before the image
and fails when they differ from the archives it publishes. The image is
pushed by then: a release that fails there is made again under a new
tag. `minosd --version` and `minosctl version`
print the version. The release workflow signs everything with keyless
cosign and stores a provenance attestation of each file and image on
GitHub.

## Versions

Tags are `vX.Y.Z`; `-alpha.N`, `-beta.N` and `-rc.N` are pre-releases.
The chart's version is `X.Y.Z`, its appVersion `vX.Y.Z`. Each release
upgrades in place from the previous one. Use `minosctl` of the hub's
release.

## Verifying a release

Every signature names the release workflow at the tag. The chart binds the
hub's image name to a digest: verify the chart, then install the file you
verified. With cosign 3:

```sh
set -e
id='https://github.com/minosfleet/minosd/.github/workflows/release.yml@refs/tags/vX.Y.Z'
issuer=https://token.actions.githubusercontent.com
att=(--repo minosfleet/minosd --signer-workflow minosfleet/minosd/.github/workflows/release.yml --source-ref refs/tags/vX.Y.Z)

# the files of the GitHub release
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
sha256sum --ignore-missing -c checksums.txt
gh attestation verify minosd_X.Y.Z_linux_amd64.tar.gz "${att[@]}"

# the chart: pull it once, then verify the digest helm printed
chart=sha256:<the chart's digest in the release notes>
pulled=$(helm pull oci://ghcr.io/minosfleet/charts/minosd --version X.Y.Z 2>&1)
grep -qx "Digest: $chart" <<<"$pulled"   # stops unless helm pulled that chart
cosign verify "ghcr.io/minosfleet/charts/minosd@$chart" \
  -a image=charts/minosd -a version=vX.Y.Z \
  --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
gh attestation verify "oci://ghcr.io/minosfleet/charts/minosd@$chart" "${att[@]}"

# the hub's digest the verified chart names (the agent images' digests:
# the tags of this release, which the hub checks itself)
helm show values ./minosd-X.Y.Z.tgz | grep -E 'digest:'

# each image by that digest
for i in minosd@sha256:<hub> minosd-agent@sha256:<agent> minosd-agent-manage@sha256:<manage>; do
  cosign verify "ghcr.io/minosfleet/$i" -a "image=${i%@*}" -a version=vX.Y.Z \
    --certificate-identity "$id" --certificate-oidc-issuer "$issuer"
  cosign verify-attestation --type spdxjson "ghcr.io/minosfleet/$i" \
    --certificate-identity "$id" --certificate-oidc-issuer "$issuer" > /dev/null
  gh attestation verify "oci://ghcr.io/minosfleet/$i" "${att[@]}"
done

# install the file that was verified, not the tag again
helm install minosd ./minosd-X.Y.Z.tgz -n minosd -f values.yaml
```

The release notes give the same steps with the digests filled in. A
signature with another `image=` than the artifact's name, or a chart whose
digest differs from the notes, is not this release.

## Limits

- The SBOMs list the Go modules in each binary, not the web interface's
  JavaScript packages, and name almost no licences. The licences are in
  [the dependency record](dependencies.md).
- No Windows and no `darwin/amd64` build.
