{{- define "bonnyread.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "bonnyread.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "bonnyread.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{ include "bonnyread.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "bonnyread.selectorLabels" -}}
app.kubernetes.io/name: {{ include "bonnyread.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "bonnyread.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "bonnyread.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/* Render-time guards (DEP-051, DEP-052). Included by every workload template. */}}
{{- define "bonnyread.validate" -}}
{{- $driver := .Values.database.driver }}
{{- if not (has $driver (list "sqlite" "postgres")) }}
{{- fail (printf "database.driver must be sqlite or postgres, not %q" $driver) }}
{{- end }}
{{- if and (gt (int .Values.replicaCount) 1) (ne $driver "postgres") }}
{{- fail "replicaCount > 1 requires database.driver=postgres: SQLite supports a single replica (DEP-016, DEP-051)" }}
{{- end }}
{{- if .Release.IsUpgrade }}
{{- if and (eq $driver "sqlite") (not .Values.database.sqliteForTests) }}
{{- fail "SQLite is for tests only. To keep the existing SQLite database, explicitly set database.driver=sqlite and database.sqliteForTests=true and retain your existing data volume settings." }}
{{- end }}
{{- $name := include "bonnyread.fullname" . }}
{{- $deployment := lookup "apps/v1" "Deployment" .Release.Namespace $name }}
{{- if not $deployment }}
{{- fail "Cannot verify the database driver of the existing Bonnyread Deployment. Keep the previous release name and name overrides. Use --dry-run=server to preview an upgrade against the cluster." }}
{{- end }}
{{- $previous := "sqlite" }}
{{- range $deployment.spec.template.spec.containers }}
{{- if eq .name "bonnyread" }}
{{- range .env }}
{{- if eq .name "BONNYREAD_DB_DSN_FILE" }}
{{- $previous = "postgres" }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- if and (eq $previous "sqlite") (eq $driver "postgres") }}
{{- fail "This release uses SQLite. To keep it for tests, explicitly set database.driver=sqlite and database.sqliteForTests=true and retain the existing data volume settings. To move to PostgreSQL, migrate and verify the data separately before installing a new release against it." }}
{{- end }}
{{- if ne $previous $driver }}
{{- fail "Changing the database driver in a Helm upgrade would replace the database. Keep database.driver=postgres for this release." }}
{{- end }}
{{- end }}
{{- if and (eq $driver "postgres") (not .Values.database.cnpg.enabled) (not .Values.database.existingSecret) }}
{{- fail "PostgreSQL requires database.existingSecret (key database.dsnKey) for an existing server or database.cnpg.enabled=true with the CloudNativePG operator installed. SQLite is for tests only (database.driver=sqlite)." }}
{{- end }}
{{- if and .Values.database.cnpg.enabled (ne $driver "postgres") }}
{{- fail "database.cnpg.enabled requires database.driver=postgres" }}
{{- end }}
{{- if and .Values.database.cnpg.enabled (or .Values.database.existingSecret .Values.database.listenDsnKey) }}
{{- fail "Choose either database.cnpg.enabled or an external database.existingSecret and optional database.listenDsnKey." }}
{{- end }}
{{- if (.Values.nzbfast.bundled | default dict).enabled }}
{{- if .Values.nzbfast.url }}
{{- fail "Choose either nzbfast.url or nzbfast.bundled.enabled." }}
{{- end }}
{{- if not .Values.secrets.existingSecret }}
{{- fail "Bundled NZBFast requires secrets.existingSecret containing the key named by secrets.keys.nzbfastKey." }}
{{- end }}
{{- if not (regexMatch "@sha256:[0-9a-f]{64}$" .Values.nzbfast.bundled.image) }}
{{- fail "nzbfast.bundled.image must be pinned by SHA-256 digest." }}
{{- end }}
{{- if or (le (int .Values.podSecurityContext.runAsUser) 0) (le (int .Values.podSecurityContext.runAsGroup) 0) (le (int .Values.podSecurityContext.fsGroup) 0) }}
{{- fail "Bundled NZBFast shares the non-root runAsUser, runAsGroup and fsGroup from podSecurityContext with Bonnyread." }}
{{- end }}
{{- if or (hasKey .Values.securityContext "runAsUser") (hasKey .Values.securityContext "runAsGroup") }}
{{- fail "Set runAsUser and runAsGroup in podSecurityContext so both Bonnyread and bundled NZBFast use the same identity." }}
{{- end }}
{{- end }}
{{- if not (or .Values.image.tag .Values.image.digest) }}
{{- fail "set image.tag (for example sha-<commit>) or image.digest" }}
{{- end }}
{{- if or .Values.metrics.podMonitor.enabled .Values.metrics.serviceMonitor.enabled }}
{{- if not (include "bonnyread.metricsSecretName" .) }}
{{- fail "metrics monitors need metrics.bearerTokenSecret.name (an API key with metrics:read) or, with PostgreSQL, metrics.scraperKey.create (DEP-060)" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "bonnyread.nzbfastName" -}}
{{- printf "%s-nzbfast" (include "bonnyread.fullname" . | trunc 55 | trimSuffix "-") }}
{{- end }}

{{- define "bonnyread.nzbfastURL" -}}
{{- if (.Values.nzbfast.bundled | default dict).enabled }}
{{- printf "http://%s:6789" (include "bonnyread.nzbfastName" .) }}
{{- else }}
{{- required "set nzbfast.url or enable nzbfast.bundled.enabled" .Values.nzbfast.url }}
{{- end }}
{{- end }}

{{- define "bonnyread.nzbfastDownloadVolume" -}}
{{- include "bonnyread.downloadVolume" (dict "values" .Values "client" "NZBFast" "field" "nzbfast.bundled.downloadVolume" "name" .Values.nzbfast.bundled.downloadVolume "reserved" (list "/config" "/watch" "/tmp" "/run/nzbfast-inputs") "reservedError" "paths.downloads must be an absolute, clean path separate from NZBFast's config, watch, tmp and secret mounts.") }}
{{- end }}

{{- define "bonnyread.downloadVolume" -}}
{{- $name := required (printf "set %s to a media.volumes[].name" .field) .name }}
{{- $path := required (printf "set paths.downloads for bundled %s" .client) .values.paths.downloads }}
{{- if or (not (isAbs $path)) (ne $path (clean $path)) (eq $path "/") }}
{{- fail "paths.downloads must be an absolute, clean directory path." }}
{{- end }}
{{- range .reserved }}
{{- if or (eq $path .) (hasPrefix (printf "%s/" .) $path) (hasPrefix (printf "%s/" $path) .) }}
{{- fail (default (printf "paths.downloads must be separate from reserved %s mounts." $.client) $.reservedError) }}
{{- end }}
{{- end }}
{{- $volume := dict }}
{{- range .values.media.volumes }}
{{- if eq .name $name }}
{{- $volume = . }}
{{- end }}
{{- end }}
{{- if not $volume }}
{{- fail (printf "%s must match a media.volumes[].name." .field) }}
{{- end }}
{{- $mount := trimSuffix "/" $volume.mountPath }}
{{- if not (or (eq $path $mount) (hasPrefix (printf "%s/" $mount) $path)) }}
{{- fail (printf "paths.downloads must be at or below the mountPath of %s." .field) }}
{{- end }}
{{- $subPath := trimPrefix "/" (trimPrefix $mount $path) }}
{{- if $volume.subPath }}
{{- $subPath = trimSuffix "/" (printf "%s/%s" $volume.subPath $subPath) }}
{{- end }}
{{- toJson (dict "claim" $volume.existingClaim "subPath" $subPath) }}
{{- end }}

{{/* The chart generates and registers the Metrics scraper key (DEP-060). */}}
{{- define "bonnyread.scraperKeyGenerated" -}}
{{- if and .Values.metrics.scraperKey.create (eq .Values.database.driver "postgres") (not .Values.metrics.bearerTokenSecret.name) }}true{{ end }}
{{- end }}

{{- define "bonnyread.metricsSecretName" -}}
{{- if .Values.metrics.bearerTokenSecret.name }}{{ .Values.metrics.bearerTokenSecret.name }}
{{- else if include "bonnyread.scraperKeyGenerated" . }}{{ include "bonnyread.fullname" . }}-metrics-scraper{{ end }}
{{- end }}

{{- define "bonnyread.metricsSecretKey" -}}
{{- if .Values.metrics.bearerTokenSecret.name }}{{ .Values.metrics.bearerTokenSecret.key }}{{ else }}token{{ end }}
{{- end }}

{{/* Pods leave migrations to the hook Job (DEP-053) whenever it runs on install. */}}
{{- define "bonnyread.migrateOff" -}}
{{- if and .Values.migrations.enabled (eq .Values.database.driver "postgres") (not .Values.database.cnpg.enabled) }}true{{ end }}
{{- end }}

{{/* BONNYREAD_OIDC_SEED: the providers with clientSecretRef replaced by the mounted file (DEP-060). */}}
{{- define "bonnyread.oidcSeed" -}}
{{- $seed := list }}
{{- range .Values.auth.oidc.providers }}
{{- if not (regexMatch "^[a-z0-9][a-z0-9-]*$" (toString .slug)) }}
{{- fail "auth.oidc.providers[].slug must be lower-case letters, digits and hyphens" }}
{{- end }}
{{- if hasKey . "clientSecret" }}
{{- fail "auth.oidc.providers[]: use clientSecretRef, never an inline clientSecret" }}
{{- end }}
{{- $provider := omit . "clientSecretRef" }}
{{- $_ := set $provider "clientSecretFile" (printf "/run/secrets/bonnyread-oidc/%s" .slug) }}
{{- $seed = append $seed $provider }}
{{- end }}
{{- toJson $seed }}
{{- end }}

{{- define "bonnyread.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository .Values.image.tag }}
{{- end }}
{{- end }}

{{- define "bonnyread.secretName" -}}
{{- default (printf "%s-secrets" (include "bonnyread.fullname" .)) .Values.secrets.existingSecret }}
{{- end }}

{{- define "bonnyread.cnpgName" -}}
{{- printf "%s-db" (include "bonnyread.fullname" .) | trunc 50 | trimSuffix "-" }}
{{- end }}

{{/* Secret and key holding the PostgreSQL DSN. CNPG generates <cluster>-app with a uri key. */}}
{{- define "bonnyread.dsnSecretName" -}}
{{- if .Values.database.cnpg.enabled }}
{{- printf "%s-app" (include "bonnyread.cnpgName" .) }}
{{- else }}
{{- .Values.database.existingSecret }}
{{- end }}
{{- end }}

{{- define "bonnyread.dsnSecretKey" -}}
{{- if .Values.database.cnpg.enabled }}uri{{ else }}{{ .Values.database.dsnKey }}{{ end }}
{{- end }}

{{- define "bonnyread.metricsPort" -}}
{{- if .Values.adminListener.enabled }}admin{{ else }}http{{ end }}
{{- end }}

{{/* Environment shared by the core and the migration Job. */}}
{{- define "bonnyread.databaseEnv" -}}
{{- if eq .Values.database.driver "postgres" }}
- name: BONNYREAD_DB_DSN_FILE
  value: /run/secrets/bonnyread-db/dsn
{{- if .Values.database.listenDsnKey }}
- name: BONNYREAD_DB_LISTEN_DSN_FILE
  value: /run/secrets/bonnyread-db/listen-dsn
{{- end }}
{{- end }}
{{- end }}

{{- define "bonnyread.databaseVolume" -}}
{{- if eq .Values.database.driver "postgres" }}
- name: db-dsn
  secret:
    secretName: {{ include "bonnyread.dsnSecretName" . }}
    defaultMode: 0440
    items:
      - key: {{ include "bonnyread.dsnSecretKey" . }}
        path: dsn
      {{- with .Values.database.listenDsnKey }}
      - key: {{ . }}
        path: listen-dsn
      {{- end }}
{{- end }}
{{- end }}

{{- define "bonnyread.databaseVolumeMount" -}}
{{- if eq .Values.database.driver "postgres" }}
- name: db-dsn
  mountPath: /run/secrets/bonnyread-db
  readOnly: true
{{- end }}
{{- end }}

{{/* Missing on installations that use --reuse-values from before D46. */}}
{{- define "bonnyread.coreEnabled" -}}
{{- if not (eq (toString ((.Values.core | default dict).enabled)) "false") }}true{{- end }}
{{- end }}

{{- define "bonnyread.trackerProxyName" -}}
{{- printf "%s-tracker-proxy" (include "bonnyread.fullname" . | trunc 49 | trimSuffix "-") -}}
{{- end }}

{{- define "bonnyread.qbittorrentName" -}}
{{- printf "%s-qbittorrent" (include "bonnyread.fullname" . | trunc 41 | trimSuffix "-") -}}
{{- end }}

{{/* Shared special-purpose destination ranges. Add site-specific CIDRs in values. */}}
{{- define "bonnyread.nonPublicCIDRs" -}}
{{- list "0.0.0.0/8" "10.0.0.0/8" "100.64.0.0/10" "127.0.0.0/8" "169.254.0.0/16" "172.16.0.0/12" "192.0.0.0/24" "192.0.2.0/24" "192.168.0.0/16" "198.18.0.0/15" "198.51.100.0/24" "203.0.113.0/24" "224.0.0.0/3" "::/96" "::ffff:0:0/96" "64:ff9b::/96" "64:ff9b:1::/48" "100::/64" "2001::/32" "2001:db8::/32" "2002::/16" "3fff::/20" "fc00::/7" "fe80::/10" "fec0::/10" "ff00::/8" | toJson -}}
{{- end }}

{{- define "bonnyread.validateCIDRs" -}}
{{- range .cidrs }}
{{- if not (regexMatch "^([0-9]{1,3}\\.){3}[0-9]{1,3}/([1-9]|[12][0-9]|3[0-2])$|^[0-9A-Fa-f:]*:[0-9A-Fa-f:]+/([1-9]|[1-9][0-9]|1[01][0-9]|12[0-8])$" (toString .)) }}
{{- fail (printf "%s requires IPv4 or IPv6 CIDRs with a nonzero prefix" $.field) }}
{{- end }}
{{- end }}
{{- end }}
