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

{{/* "true" when lookup reaches the cluster. helm template, --dry-run=client
and GitOps renderers (Argo CD, Flux's helm-controller in template mode)
return nothing from lookup; every namespace has the "default" ServiceAccount. */}}
{{- define "openbase.cluster" -}}
{{- if (lookup "v1" "ServiceAccount" .Release.Namespace "default") -}}true{{- end -}}
{{- end -}}

{{/* A Secret value: the explicit one from values, else the one already in
the cluster, else a fresh random one. Without cluster access a random value
would change on every render (and rotate the keys), so rendering fails. */}}
{{- define "openbase.keep" -}}
{{- if .value -}}
{{- .value -}}
{{- else -}}
{{- $s := lookup "v1" "Secret" .ns .name -}}
{{- if and $s $s.data (hasKey $s.data .key) -}}
{{- index $s.data .key | b64dec -}}
{{- else if .cluster -}}
{{- randAlphaNum 48 -}}
{{- else -}}
{{- fail (printf "cannot generate %s in Secret %s: helm cannot read the cluster (helm template, --dry-run or a GitOps renderer such as Argo CD), so the value would change on every render. Set %s or secrets.existingSecret (see docs/kubernetes.md, GitOps)." .key .name .setting) -}}
{{- end -}}
{{- end -}}
{{- end -}}