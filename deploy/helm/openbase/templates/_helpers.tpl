{{/* SPDX-FileCopyrightText: 2026 Afterfault */}}
{{/* SPDX-License-Identifier: AGPL-3.0-only */}}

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

{{/* "true" when more than one control-plane replica can run at once: a
fixed replica count above 1 or an autoscaler. */}}
{{- define "openbase.multiReplica" -}}
{{- $cp := .Values.controlPlane -}}
{{- if or $cp.autoscaling.enabled (gt (int $cp.replicas) 1) -}}true{{- end -}}
{{- end -}}

{{/* "true" when several replicas cannot all mount the blob volume from
different nodes, so they must share one node. */}}
{{- define "openbase.sameNode" -}}
{{- if and (include "openbase.multiReplica" .) .Values.persistence.enabled (not (has "ReadWriteMany" .Values.persistence.accessModes)) -}}true{{- end -}}
{{- end -}}

{{/* OPENBASE_WARM_POOLS from sessions.warmPool.pools:
"name:key=value,...;name2:...". Keys are checked here so a typo fails the
render instead of the control plane's start. */}}
{{- define "openbase.warmPools" -}}
{{- $keys := list "size" "min" "max" "headless" "viewport" "runtimeClass" "maxAge" "ratio" "region" -}}
{{- $pools := list -}}
{{- range $i, $p := .Values.sessions.warmPool.pools -}}
{{- if not (kindIs "map" $p) -}}
{{- fail (printf "sessions.warmPool.pools[%d] must be a map" $i) -}}
{{- end -}}
{{- $name := toString (required (printf "sessions.warmPool.pools[%d].name is required" $i) $p.name) -}}
{{- if not (regexMatch "^[a-z0-9-]{1,32}$" $name) -}}
{{- fail (printf "sessions.warmPool.pools[%d].name %q must be 1-32 characters of a-z, 0-9 and -" $i $name) -}}
{{- end -}}
{{- range $k, $v := $p -}}
{{- if and (ne $k "name") (not (has $k $keys)) -}}
{{- fail (printf "sessions.warmPool.pools[%d] (%s): unknown key %q; allowed: name, %s" $i $name $k (join ", " $keys)) -}}
{{- end -}}
{{- end -}}
{{- $kv := list -}}
{{- range $k := $keys -}}
{{- $v := index $p $k -}}
{{- if not (kindIs "invalid" $v) -}}
{{- $kv = append $kv (printf "%s=%v" $k $v) -}}
{{- end -}}
{{- end -}}
{{- $pools = append $pools (printf "%s:%s" $name (join "," $kv)) -}}
{{- end -}}
{{- join ";" $pools -}}
{{- end -}}

{{/* Runtime classes session Pods may use: the installation's and every warm
pool's own. Empty when sessions.runtimeClassName is empty (no restriction,
as before warm pools). */}}
{{- define "openbase.runtimeClasses" -}}
{{- $base := .Values.sessions.runtimeClassName -}}
{{- if $base -}}
{{- $all := list $base -}}
{{- range .Values.sessions.warmPool.pools -}}
{{- if and (kindIs "map" .) .runtimeClass -}}
{{- $all = append $all (toString .runtimeClass) -}}
{{- end -}}
{{- end -}}
{{- range $all -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$" .) -}}
{{- fail (printf "runtime class %q is not a valid RuntimeClass name" .) -}}
{{- end -}}
{{- end -}}
{{- join "," (uniq $all) -}}
{{- end -}}
{{- end -}}

{{/* Settings that only fail at run time otherwise. */}}
{{- define "openbase.validateScale" -}}
{{- $cp := .Values.controlPlane -}}
{{- $w := .Values.sessions.warmPool -}}
{{- if lt (int $cp.replicas) 1 -}}
{{- fail "controlPlane.replicas must be at least 1" -}}
{{- end -}}
{{- if and $cp.autoscaling.keda.enabled (not $cp.autoscaling.enabled) -}}
{{- fail "controlPlane.autoscaling.keda.enabled needs controlPlane.autoscaling.enabled" -}}
{{- end -}}
{{- if $cp.autoscaling.enabled -}}
{{- if or (lt (int $cp.autoscaling.minReplicas) 1) (lt (int $cp.autoscaling.maxReplicas) (int $cp.autoscaling.minReplicas)) -}}
{{- fail "controlPlane.autoscaling needs 1 <= minReplicas <= maxReplicas" -}}
{{- end -}}
{{- end -}}
{{- if and (include "openbase.multiReplica" .) (not .Values.persistence.enabled) -}}
{{- fail "more than one control-plane replica needs shared blob storage: set persistence.enabled (ReadWriteMany, or ReadWriteOnce with every replica on one node)" -}}
{{- end -}}
{{- end -}}
