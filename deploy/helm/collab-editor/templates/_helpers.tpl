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
{{/*
"true" for a load-test release: loadTest: true (values-loadtest.yaml,
values-loadtest-edge.yaml), or an edge limit above production's, flagged or
not. Call after collab.edgeRateLimit.check, which validates the numbers.
*/}}
{{- define "collab.isLoadTest" -}}
{{- $lt := .Values.loadTest -}}
{{- $max := include "collab.edgeRateLimit.prodMax" . | fromJson -}}
{{- range $key := list "average" "burst" -}}
{{- if gt (float64 (get $.Values.ingress.rateLimit $key)) (float64 (get $max $key)) -}}
{{- $lt = true -}}
{{- end -}}
{{- end -}}
{{- if $lt -}}true{{- end -}}
{{- end -}}
{{/*
Who gets which route (#242). Traefik sends a request to the most specific
matching rule, and two releases with the same rule tie on their router names,
so an Ingress without a host outside collab-prod could take production's
traffic. Outside collab-prod a route therefore needs a host, and a load test
a host of its own whose first label starts with "loadtest"
(loadtest.<domain>). collab-prod refuses such a host, so a load-test host can
never be production's.
Any other release's host is also checked against the host production is
served on (#250): a host-less production Ingress loses to any Ingress naming
that host (the ALB DNS name today, the .kz domain later). So outside
collab-prod a host's first label must be "dev" or start with "loadtest"
(lower case, no wildcard, no trailing dot), and collab-prod refuses both, so
the two sets never meet.
*/}}
{{- define "collab.route.check" -}}
{{- $host := toString (.Values.ingress.host | default "") -}}
{{- if eq .Release.Namespace "collab-prod" -}}
{{- if regexMatch "^(?i)loadtest" $host -}}
{{- fail (printf "ingress.host=%s is for load tests and must not be deployed to collab-prod" $host) -}}
{{- end -}}
{{- if regexMatch "^(?i)dev\\." $host -}}
{{- fail (printf "ingress.host=%s is for other namespaces and must not be deployed to collab-prod" $host) -}}
{{- end -}}
{{- else if .Values.ingress.enabled -}}
{{- if not $host -}}
{{- fail (printf "ingress.host is empty: outside collab-prod a route needs its own host, or the release in %s shares production's route (an empty host matches every request). Set ingress.host (dev.<domain>, or loadtest.<domain> for a load test) or ingress.enabled: false" .Release.Namespace) -}}
{{- end -}}
{{- if and (eq (include "collab.isLoadTest" .) "true") (not (regexMatch "^loadtest[a-z0-9-]*\\.[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $host)) -}}
{{- fail (printf "ingress.host=%s: a load test (loadTest: true or a raised ingress.rateLimit) with a route needs its own host, and its first label must start with loadtest (loadtest.<domain>), which collab-prod refuses" $host) -}}
{{- end -}}
{{- if not (regexMatch "^(dev|loadtest[a-z0-9-]*)\\.[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $host) -}}
{{- fail (printf "ingress.host=%s: outside collab-prod a host's first label must be dev or start with loadtest (dev.<domain>, loadtest.<domain>), which collab-prod refuses, so no other release takes production's host (the ALB name or the domain)" $host) -}}
{{- end -}}
{{- end -}}
{{- end -}}
