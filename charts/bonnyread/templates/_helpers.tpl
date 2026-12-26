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
{{- if and (eq $driver "postgres") (not .Values.database.cnpg.enabled) (not .Values.database.existingSecret) }}
{{- fail "database.driver=postgres requires database.existingSecret (key database.dsnKey) or database.cnpg.enabled" }}
{{- end }}
{{- if and .Values.database.cnpg.enabled (ne $driver "postgres") }}
{{- fail "database.cnpg.enabled requires database.driver=postgres" }}
{{- end }}
{{- if not (or .Values.image.tag .Values.image.digest) }}
{{- fail "set image.tag (for example sha-<commit>) or image.digest" }}
{{- end }}
{{- if or .Values.metrics.podMonitor.enabled .Values.metrics.serviceMonitor.enabled }}
{{- if not .Values.metrics.bearerTokenSecret.name }}
{{- fail "metrics monitors need metrics.bearerTokenSecret.name: an API key with metrics:read (DEP-060)" }}
{{- end }}
{{- end }}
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
{{- end }}
{{- end }}

{{- define "bonnyread.databaseVolumeMount" -}}
{{- if eq .Values.database.driver "postgres" }}
- name: db-dsn
  mountPath: /run/secrets/bonnyread-db
  readOnly: true
{{- end }}
{{- end }}
