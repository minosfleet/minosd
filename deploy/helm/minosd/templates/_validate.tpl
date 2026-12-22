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
{{- include "minosd.validateStore" . -}}
{{- range $key := list "agentImage" "agentManageImage" -}}
{{- $ref := index $.Values.hub $key | default "" -}}
{{- if and $ref (not (regexMatch "^[^\\s@]+@sha256:[0-9a-f]{64}$" $ref)) -}}
{{- fail (printf "minosd: hub.%s %q is not pinned by digest; write it as registry/name[:tag]@sha256:<64 hex>, or leave it empty (the hub refuses an agent image without a digest too)" $key $ref) -}}
{{- end -}}
{{- end -}}
{{- $observe := .Values.hub.agentImage | default "" -}}
{{- $manage := .Values.hub.agentManageImage | default "" -}}
{{- if and $observe (eq $observe $manage) -}}
{{- fail "minosd: hub.agentManageImage is the same as hub.agentImage: give the image of the manage mode, or leave both empty" -}}
{{- end -}}
{{- if and $observe $manage .Values.hub.agentRegistry -}}
{{- fail "minosd: hub.agentRegistry is not used when hub.agentImage and hub.agentManageImage are both given: leave it empty, or one of them" -}}
{{- end -}}
{{- /* Two pairs of times the hub refuses at its start in the wrong order,
one often changed without the other. mustDateModify reads a duration as the
hub does. */ -}}
{{- range $pair := list (list "groupsRefresh" "groupsMaxAge") (list "agentStale" "agentSilence") -}}
{{- $low := index $.Values.hub (first $pair) -}}
{{- $high := index $.Values.hub (last $pair) -}}
{{- if and $low $high -}}
{{- $day := toDate "2006-01-02" "2000-01-01" -}}
{{- if not ((mustDateModify $low $day).Before (mustDateModify $high $day)) -}}
{{- fail (printf "minosd: hub.%s (%s) must be below hub.%s (%s): set both" (first $pair) $low (last $pair) $high) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- with .Values.hub.agentRegistry -}}
{{- if not (regexMatch "^[a-z0-9]+([.-][a-z0-9]+)*(:[0-9]{1,5})?(/[a-z0-9]+([._-]+[a-z0-9]+)*)+$" .) -}}
{{- fail (printf "minosd: hub.agentRegistry %q is not a registry and a path; write it as registry.example/minosfleet, with no scheme, tag or trailing slash" .) -}}
{{- end -}}
{{- end -}}
{{- end -}}


{{/*
The store. These repeat what values.schema.json says where a mistake
would reach the hub unseen (--skip-schema-validation), and add what the
schema cannot say well. Every value is read with dig: an upgrade with
--reuse-values keeps a values tree without store.postgres.
*/}}
{{- define "minosd.validateStore" -}}
{{- $type := include "minosd.storeType" . -}}
{{- if not (has $type (list "sqlite" "postgres")) -}}
{{- fail (printf "minosd: store.type %q is not sqlite or postgres" $type) -}}
{{- end -}}
{{- if eq $type "postgres" -}}
{{- $pg := dig "postgres" (dict) .Values.store -}}
{{- range $key := list "password" "passwordValue" "dsn" "uri" -}}
{{- if hasKey $pg $key -}}
{{- fail (printf "minosd: store.postgres.%s: the chart takes no password or connection string as a value; put the password in a Secret and name it in store.postgres.existingSecret.name" $key) -}}
{{- end -}}
{{- end -}}
{{- if not (dig "host" "" $pg) -}}
{{- fail "minosd: store.postgres.host is empty; with store.type postgres, set it to the host name or address of your PostgreSQL server (for CloudNativePG, the Service <cluster>-rw.<namespace>.svc)" -}}
{{- end -}}
{{- if not (dig "existingSecret" "name" "" $pg) -}}
{{- fail "minosd: store.postgres.existingSecret.name is empty; name the Secret in the release namespace that holds the database password (for CloudNativePG, <cluster>-app). The chart takes no password as a value" -}}
{{- end -}}
{{- if not (dig "existingSecret" "passwordKey" "password" $pg) -}}
{{- fail "minosd: store.postgres.existingSecret.passwordKey is empty; name the key of the Secret that holds the password" -}}
{{- end -}}
{{- $mode := dig "sslMode" "verify-full" $pg -}}
{{- if not (has $mode (list "disable" "allow" "prefer" "require" "verify-ca" "verify-full")) -}}
{{- fail (printf "minosd: store.postgres.sslMode %q is not one of disable, allow, prefer, require, verify-ca, verify-full" (toString $mode)) -}}
{{- end -}}
{{- if and (dig "ca" "secret" "name" "" $pg) (dig "ca" "configMap" "name" "" $pg) -}}
{{- fail "minosd: store.postgres.ca names both a Secret and a ConfigMap; give the server's CA certificate from one of them" -}}
{{- end -}}
{{- $port := dig "port" 5432 $pg -}}
{{- if or (lt (int $port) 1) (gt (int $port) 65535) (ne (toString (int $port)) (toString $port)) -}}
{{- fail (printf "minosd: store.postgres.port %v is not a port from 1 to 65535" $port) -}}
{{- end -}}
{{- range $key := list "host" "database" "user" -}}
{{- if regexMatch "[\\x00-\\x1f\\x7f]" (toString (dig $key "" $pg)) -}}
{{- fail (printf "minosd: store.postgres.%s holds a control character" $key) -}}
{{- end -}}
{{- end -}}
{{- $host := toString (dig "host" "" $pg) -}}
{{- if or (gt (len $host) 253) (not (regexMatch "^[-A-Za-z0-9._:]+$" $host)) -}}
{{- fail (printf "minosd: store.postgres.host %q is not one host name or IP address: letters, digits, '-', '.', '_' and ':' only, at most 253 characters; no list of hosts (a comma) and no socket directory (a leading /)" $host) -}}
{{- end -}}
{{- $params := dig "params" (dict) $pg -}}
{{- /* dbname's alias database: pgx reads either, and the later wins. */ -}}
{{- $refused := list "password" "passfile" "sslpassword" "sslkey" "sslcert" "sslrootcert" "service" "servicefile" "host" "hostaddr" "port" "dbname" "database" "user" "sslmode" -}}
{{- /* What libpq acts on itself and pgx does not know: pgx sends such a name
to the server as a setting of the session, and the server refuses the
connection. render-test.sh holds the list against pgx. */ -}}
{{- $unknown := list "keepalives" "keepalives_idle" "keepalives_interval" "keepalives_count" "fallback_application_name" "load_balance_hosts" "requirepeer" "replication" "gssencmode" "gsslib" "gssdelegation" "sslcompression" "sslcrl" "sslcrldir" "sslkeylogfile" "ssl_min_protocol_version" "ssl_max_protocol_version" "scram_client_key" "scram_server_key" "oauth_issuer" "oauth_client_id" "oauth_client_secret" "oauth_scope" -}}
{{- range $key, $value := $params -}}
{{- if not (regexMatch "^[a-z_]+$" $key) -}}
{{- fail (printf "minosd: store.postgres.params.%s is not a libpq parameter name: lower-case letters and underscores" $key) -}}
{{- end -}}
{{- if has $key $refused -}}
{{- fail (printf "minosd: store.postgres.params.%s is refused: a credential, a file of one, or a parameter the chart sets from store.postgres itself. The password comes from store.postgres.existingSecret" $key) -}}
{{- end -}}
{{- if has $key $unknown -}}
{{- fail (printf "minosd: store.postgres.params.%s is refused: the hub's driver (pgx) does not act on it and would send it to the server, which refuses the connection" $key) -}}
{{- end -}}
{{- if or (kindIs "map" $value) (kindIs "slice" $value) (kindIs "invalid" $value) -}}
{{- fail (printf "minosd: store.postgres.params.%s is not a string or a number" $key) -}}
{{- end -}}
{{- if regexMatch "[\\x00-\\x1f\\x7f]" (toString $value) -}}
{{- fail (printf "minosd: store.postgres.params.%s holds a control character" $key) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end -}}
