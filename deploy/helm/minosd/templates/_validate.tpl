{{/*
Checks that do not depend on a role, run once by templates/validate.yaml.
Each refusal starts with "minosd:", names the value and says how to fix it.

The image checks repeat what values.schema.json says, so that they hold
also when the schema is skipped (helm --skip-schema-validation). Values
added after a release are read with dig: an upgrade with --reuse-values
keeps the old values tree, which does not have them. image.allowTagOnly
counts only as the boolean true, and only in the chart of the source tree
(version 0.0.0-dev): the chart of a release never runs an image by tag, also
when an upgrade with --reuse-values carries the escape over from a
development install.
*/}}
{{- define "minosd.validate" -}}
{{- $digest := .Values.image.digest | default "" -}}
{{- $escape := dig "allowTagOnly" false .Values.image -}}
{{- if not (kindIs "bool" $escape) -}}
{{- fail (printf "minosd: image.allowTagOnly is %q, not true or false; write the boolean true or false, unquoted" (toString $escape)) -}}
{{- end -}}
{{- if $digest -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}
{{- fail (printf "minosd: image.digest %q is not a digest; write sha256: and the 64 lowercase hex digits of the hub's image" $digest) -}}
{{- end -}}
{{- else if not $escape -}}
{{- fail "minosd: image.digest is empty, and the chart installs the hub's image only by digest. Install the chart of a release, which sets it to the image of that release (docs/install.md, \"The Helm chart\"), or set image.digest to sha256:<64 hex> of an image you built or verified. For local development only, image.allowTagOnly: true runs image.repository:image.tag instead" -}}
{{- else if ne .Chart.Version "0.0.0-dev" -}}
{{- fail (printf "minosd: image.allowTagOnly is true and image.digest is empty, but this is the chart %s of a release: only the chart of the source tree (version 0.0.0-dev) runs an image by tag. Remove image.allowTagOnly and leave image.digest to the release's own, or set it; an upgrade with --reuse-values keeps values of an earlier install, so upgrade with --reset-then-reuse-values" .Chart.Version) -}}
{{- end -}}
{{- range $key := list "agentImage" "agentManageImage" -}}
{{- $ref := index $.Values.hub $key | default "" -}}
{{- if and $ref (not (regexMatch "^[^\\s@]+@sha256:[0-9a-f]{64}$" $ref)) -}}
{{- fail (printf "minosd: hub.%s %q is not pinned by digest; write it as registry/name[:tag]@sha256:<64 hex>, or leave it empty (the hub refuses an agent image without a digest too)" $key $ref) -}}
{{- end -}}
{{- end -}}
{{- end -}}
