{{- define "collab.name" -}}collab-editor{{- end -}}
{{- define "collab.labels" -}}
app.kubernetes.io/name: {{ include "collab.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Values.image.tag | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}
{{- define "collab.selector" -}}
app.kubernetes.io/name: {{ include "collab.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{/*
Per-client-IP edge rate limit (ingress.rateLimit, #187). Both values must be
whole numbers above 0. In the collab-prod namespace they may not exceed the
production limit below, whatever values file or --set raised them: the
ceiling lives in the chart, not in values, so only a reviewed change to this
file can move it. Raised limits for a load test (values-loadtest-edge.yaml)
render only outside collab-prod.
*/}}
{{- define "collab.edgeRateLimit.prodMax" -}}
{{- dict "average" 50 "burst" 100 | toJson -}}
{{- end -}}
{{- define "collab.edgeRateLimit.check" -}}
{{- $limit := .Values.ingress.rateLimit -}}
{{- if not (kindIs "map" $limit) -}}
{{- fail "ingress.rateLimit must set average and burst" -}}
{{- end -}}
{{- $max := include "collab.edgeRateLimit.prodMax" . | fromJson -}}
{{- range $key := list "average" "burst" -}}
{{- $v := get $limit $key -}}
{{- if not (or (kindIs "float64" $v) (kindIs "int64" $v) (kindIs "int" $v)) -}}
{{- fail (printf "ingress.rateLimit.%s must be a number, got %q" $key (toString $v)) -}}
{{- end -}}
{{- if or (le (float64 $v) 0.0) (ne (float64 $v) (float64 (int64 $v))) -}}
{{- fail (printf "ingress.rateLimit.%s must be a whole number above 0, got %v" $key $v) -}}
{{- end -}}
{{- if and (eq $.Release.Namespace "collab-prod") (gt (float64 $v) (float64 (get $max $key))) -}}
{{- fail (printf "ingress.rateLimit.%s=%v is above the production edge limit of %v and must not be deployed to collab-prod; raised edge limits are for load tests outside collab-prod only (values-loadtest-edge.yaml, _docs/deploy.md)" $key (int64 $v) (get $max $key)) -}}
{{- end -}}
{{- end -}}
{{- end -}}
