{{/* The release's full name: the release name, with "minosd" unless it already says so. */}}
{{- define "minosd.fullname" -}}
{{- if contains "minosd" .Release.Name -}}
{{- .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-minosd" .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "minosd.selectorLabels" -}}
app.kubernetes.io/name: minosd
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "minosd.labels" -}}
{{ include "minosd.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: minosd
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "minosd.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "minosd.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{- define "minosd.image" -}}
{{- if .Values.image.digest -}}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest -}}
{{- else -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}
{{- end -}}

{{- define "minosd.claimName" -}}
{{- default (printf "%s-data" (include "minosd.fullname" .)) .Values.persistence.existingClaim -}}
{{- end -}}

{{/*
The roles to deploy, in a fixed order, as a list of names. Refuses what this
version of the hub cannot run: SQLite is one file that one process writes,
so with it the chart runs exactly one pod.
*/}}
{{- define "minosd.roles" -}}
{{- $enabled := list -}}
{{- $pods := 0 -}}
{{- range $name := list "all" "api" "worker" "gateway" -}}
{{- $r := index $.Values.roles $name -}}
{{- if $r.enabled -}}
{{- $enabled = append $enabled $name -}}
{{- $pods = add $pods $r.replicas -}}
{{- end -}}
{{- end -}}
{{- if eq (len $enabled) 0 -}}
{{- fail "roles: enable at least one role" -}}
{{- end -}}
{{- if and (has "all" $enabled) (gt (len $enabled) 1) -}}
{{- fail "roles: \"all\" already runs every role; enable either \"all\" or the separate roles" -}}
{{- end -}}
{{- if and (eq .Values.store.type "sqlite") (gt (int $pods) 1) -}}
{{- fail (printf "roles: %d pods would share one SQLite file; with store.type sqlite the hub runs as one pod (roles.all, replicas 1). Separate roles and more replicas need a shared store: an external PostgreSQL, which the chart does not take yet" (int $pods)) -}}
{{- end -}}
{{- $minGrace := add .Values.preStopSleepSeconds .Values.hub.drainDelaySeconds .Values.hub.shutdownGraceSeconds -}}
{{- if lt (int .Values.terminationGracePeriodSeconds) (int $minGrace) -}}
{{- fail (printf "terminationGracePeriodSeconds is %d; it must be at least preStopSleepSeconds + hub.drainDelaySeconds + hub.shutdownGraceSeconds = %d" (int .Values.terminationGracePeriodSeconds) (int $minGrace)) -}}
{{- end -}}
{{- join "," $enabled -}}
{{- end -}}

{{/* Whether a role serves the public API. */}}
{{- define "minosd.servesAPI" -}}
{{- if or (eq . "all") (eq . "api") }}true{{ else }}false{{ end -}}
{{- end -}}

{{/* Whether a role serves the agent link. */}}
{{- define "minosd.servesLink" -}}
{{- if or (eq . "all") (eq . "gateway") }}true{{ else }}false{{ end -}}
{{- end -}}
