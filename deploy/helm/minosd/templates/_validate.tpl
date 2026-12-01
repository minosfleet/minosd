{{/*
Checks that do not depend on a role, run once by templates/validate.yaml.
Each refusal starts with "minosd:", names the value and says how to fix it.

The image checks repeat what values.schema.json says, so that they hold
also when the schema is skipped (helm --skip-schema-validation). Values
added after a release are read with dig: an upgrade with --reuse-values
keeps the old values tree, which does not have them.
*/}}
{{- define "minosd.validate" -}}
{{- $digest := .Values.image.digest | default "" -}}
{{- if $digest -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}
{{- fail (printf "minosd: image.digest %q is not a digest; write sha256: and the 64 lowercase hex digits of the hub's image" $digest) -}}
{{- end -}}
{{- else if not (dig "allowTagOnly" false .Values.image) -}}
{{- fail "minosd: image.digest is empty, and the chart installs the hub's image only by digest. Install the chart of a release, which sets it to the image of that release (docs/install.md, \"The Helm chart\"), or set image.digest to sha256:<64 hex> of an image you built or verified. For local development only, image.allowTagOnly: true runs image.repository:image.tag instead" -}}
{{- end -}}
{{- range $key := list "agentImage" "agentManageImage" -}}
{{- $ref := index $.Values.hub $key | default "" -}}
{{- if and $ref (not (regexMatch "^[^\\s@]+@sha256:[0-9a-f]{64}$" $ref)) -}}
{{- fail (printf "minosd: hub.%s %q is not pinned by digest; write it as registry/name[:tag]@sha256:<64 hex>, or leave it empty (the hub refuses an agent image without a digest too)" $key $ref) -}}
{{- end -}}
{{- end -}}
{{- end -}}
