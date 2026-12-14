{{- define "pgbouncer.name" -}}pgbouncer{{- end -}}
{{- define "pgbouncer.labels" -}}
app.kubernetes.io/name: {{ include "pgbouncer.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/component: database-pooler
app.kubernetes.io/part-of: collab-editor
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}
{{- define "pgbouncer.selector" -}}
app.kubernetes.io/name: {{ include "pgbouncer.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{/* Server connections of one replica; the checks fail the render. */}}
{{- define "pgbouncer.poolSize" -}}
{{- $replicas := int .Values.replicaCount -}}
{{- $total := int .Values.serverConnections -}}
{{- if lt $replicas 1 }}{{ fail "replicaCount must be at least 1" }}{{ end -}}
{{- if lt $total $replicas }}{{ fail "serverConnections must be at least replicaCount" }}{{ end -}}
{{- if ne (mod $total $replicas) 0 }}{{ fail "serverConnections must be a multiple of replicaCount" }}{{ end -}}
{{- div $total $replicas -}}
{{- end -}}
