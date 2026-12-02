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
{{- if and (eq (include "minosd.storeType" .) "sqlite") (gt (int $pods) 1) -}}
{{- fail (printf "roles: %d pods would share one SQLite file; with store.type sqlite the hub runs as one pod (roles.all, replicas 1). Separate roles and more replicas need a shared store: your own PostgreSQL, with store.type postgres" (int $pods)) -}}
{{- end -}}
{{- range $name := list "all" "gateway" -}}
{{- $r := index $.Values.roles $name -}}
{{- if and $r.enabled (gt (int $r.replicas) 1) -}}
{{- fail (printf "roles.%s.replicas is %d: the agent link is served by one process (docs/hub.md, \"Several replicas\"), so roles.%s runs one replica; run more replicas of roles.api and roles.worker instead" $name (int $r.replicas) $name) -}}
{{- end -}}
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

{{/* The store: sqlite or postgres. Read with dig: an upgrade with
--reuse-values keeps an older values tree. */}}
{{- define "minosd.storeType" -}}
{{- dig "type" "sqlite" .Values.store -}}
{{- end -}}

{{/* Whether a pod of the role has the data volume: every pod with SQLite,
whose file is there; with PostgreSQL only a pod that serves the agent link,
whose CA's two files are there. Called with (dict "role" ... "root" $). */}}
{{- define "minosd.hasData" -}}
{{- if or (eq (include "minosd.storeType" .root) "sqlite") (eq (include "minosd.servesLink" .role) "true") }}true{{ else }}false{{ end -}}
{{- end -}}

{{/* Whether any pod of the release has the data volume. */}}
{{- define "minosd.anyData" -}}
{{- $any := false -}}
{{- range $role := splitList "," (include "minosd.roles" .) -}}
{{- if eq (include "minosd.hasData" (dict "role" $role "root" $)) "true" -}}
{{- $any = true -}}
{{- end -}}
{{- end -}}
{{- $any -}}
{{- end -}}

{{/* A value in libpq's key=value form: in single quotes, with a backslash
and a single quote escaped by a backslash. */}}
{{- define "minosd.pgQuote" -}}
'{{ toString . | replace "\\" "\\\\" | replace "'" "\\'" }}'
{{- end -}}

{{/* Where the store's files are mounted in the pod. */}}
{{- define "minosd.storeDSNPath" -}}/etc/minosd/store/dsn{{- end -}}
{{- define "minosd.storePasswordPath" -}}/run/secrets/minosd/store/password{{- end -}}
{{- define "minosd.storeUserPath" -}}/run/secrets/minosd/store/user{{- end -}}
{{- define "minosd.storeCAPath" -}}/etc/minosd/store-ca/ca.crt{{- end -}}

{{/* The connection string of store.postgres, in libpq's key=value form,
every value quoted. It holds no password and no user name from a Secret:
those reach the hub as files of their own. */}}
{{- define "minosd.storeDSN" -}}
{{- $pg := dig "postgres" (dict) .Values.store -}}
{{- $secret := dig "existingSecret" (dict) $pg -}}
{{- $ca := dig "ca" (dict) $pg -}}
{{- $parts := list -}}
{{- $parts = append $parts (printf "host=%s" (include "minosd.pgQuote" (dig "host" "" $pg))) -}}
{{- $parts = append $parts (printf "port=%s" (include "minosd.pgQuote" (int (dig "port" 5432 $pg)))) -}}
{{- $parts = append $parts (printf "dbname=%s" (include "minosd.pgQuote" (dig "database" "minosd" $pg))) -}}
{{- if not (dig "userKey" "" $secret) -}}
{{- $parts = append $parts (printf "user=%s" (include "minosd.pgQuote" (dig "user" "minosd" $pg))) -}}
{{- end -}}
{{- $parts = append $parts (printf "sslmode=%s" (include "minosd.pgQuote" (dig "sslMode" "verify-full" $pg))) -}}
{{- if or (dig "secret" "name" "" $ca) (dig "configMap" "name" "" $ca) -}}
{{- $parts = append $parts (printf "sslrootcert=%s" (include "minosd.pgQuote" (include "minosd.storeCAPath" .))) -}}
{{- end -}}
{{- $params := dig "params" (dict) $pg -}}
{{- range $k := keys $params | sortAlpha -}}
{{- $parts = append $parts (printf "%s=%s" $k (include "minosd.pgQuote" (index $params $k))) -}}
{{- end -}}
{{- join " " $parts -}}
{{- end -}}
