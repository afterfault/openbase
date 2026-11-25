{{- define "openbase.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 50 | trimSuffix "-" -}}
{{- else if contains "openbase" .Release.Name -}}
{{- .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-openbase" .Release.Name | trunc 50 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "openbase.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: openbase
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "openbase.selector" -}}
app.kubernetes.io/name: openbase
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: control-plane
{{- end -}}

{{- define "openbase.sessionsNamespace" -}}
{{- .Values.sessions.namespace | default (printf "%s-sessions" .Release.Namespace) -}}
{{- end -}}

{{- define "openbase.image" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "openbase.browserImage" -}}
{{- printf "%s:%s" .Values.browser.image.repository (.Values.browser.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "openbase.secretName" -}}
{{- .Values.secrets.existingSecret | default (include "openbase.fullname" .) -}}
{{- end -}}

{{- define "openbase.databaseSecret" -}}
{{- if .Values.postgres.bundled -}}
{{- printf "%s-postgres" (include "openbase.fullname" .) -}}
{{- else -}}
{{- required "postgres.external.existingSecret is required when postgres.bundled is false" .Values.postgres.external.existingSecret -}}
{{- end -}}
{{- end -}}

{{- define "openbase.databaseKey" -}}
{{- if .Values.postgres.bundled -}}database-url{{- else -}}{{ .Values.postgres.external.key }}{{- end -}}
{{- end -}}

{{/* A value kept from the existing Secret, or a fresh random one. */}}
{{- define "openbase.keep" -}}
{{- $s := lookup "v1" "Secret" .ns .name -}}
{{- if and $s $s.data (hasKey $s.data .key) -}}
{{- index $s.data .key | b64dec -}}
{{- else -}}
{{- randAlphaNum 48 -}}
{{- end -}}
{{- end -}}
