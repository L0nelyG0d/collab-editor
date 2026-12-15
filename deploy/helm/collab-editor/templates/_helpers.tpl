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
Who gets which route (#242, #250), on top of collab.checkHost below. Traefik
sends a request to the most specific matching rule, so a release outside
collab-prod must never name a host that production, or another release, is
served on. Hosts are compared lower-case and without a trailing dot, as the
Ingress renders them. Outside collab-prod:
- a host's first label must be "dev" or start with "loadtest"
  (dev.<domain>, loadtest.<domain>), and collab-prod refuses both, so the two
  sets never meet, whatever production's hosts are later (#250);
- dev.* hosts are collab-dev's own (its load-test overlays of #183 and #187
  run on them); every other namespace, such as one made for a load test,
  needs loadtest* hosts, so it takes neither production's nor dev's traffic
  (#242).
The same holds for obs.host (collab.route.checkHost below).
An empty ingress.hosts is refused by collab.checkHost (ingress.yaml).
*/}}
{{- define "collab.route.check" -}}
{{- $ns := .Release.Namespace -}}
{{- $enabled := .Values.ingress.enabled -}}
{{- range $h := (.Values.ingress.hosts | default list) -}}
{{- include "collab.route.checkHost" (dict "ns" $ns "enabled" $enabled "field" "ingress.hosts" "host" $h) -}}
{{- end -}}
{{- end -}}

{{- /*
collab.route.checkHost (dict "ns" <namespace> "enabled" <ingress.enabled>
"field" <values key> "host" <host>) is the rule above for one host. Every
Ingress rule's host goes through it: ingress.hosts (ingress.yaml) and obs.host
(obs-redirect.yaml, red-team F1 on PR #236). collab-prod's refusals hold even
with the Ingress disabled.
*/ -}}
{{- define "collab.route.checkHost" -}}
{{- $host := .host | toString | lower | trimSuffix "." -}}
{{- if eq .ns "collab-prod" -}}
{{- if hasPrefix "loadtest" $host -}}
{{- fail (printf "%s: %s is for load tests and must not be deployed to collab-prod" .field .host) -}}
{{- end -}}
{{- if hasPrefix "dev." $host -}}
{{- fail (printf "%s: %s is for other namespaces and must not be deployed to collab-prod" .field .host) -}}
{{- end -}}
{{- else if .enabled -}}
{{- if not (regexMatch "^(dev|loadtest[a-z0-9-]*)\\.[a-z0-9]([a-z0-9.-]*[a-z0-9])?$" $host) -}}
{{- fail (printf "%s: %s: outside collab-prod (here %s) a host's first label must be dev or start with loadtest (dev.<domain>, loadtest.<domain>), which collab-prod refuses, so no other release takes production's host" .field .host .ns) -}}
{{- end -}}
{{- if and (ne .ns "collab-dev") (not (hasPrefix "loadtest" $host)) -}}
{{- fail (printf "%s: %s: dev.* hosts are collab-dev's; a release in %s (a load test, for example) needs its own hosts, whose first label must start with loadtest (loadtest.<domain>), which collab-prod refuses" .field .host .ns) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /*
Hosts that only the collab-prod release may serve (#250, #289). Traefik
gives the longest rule the priority, so any other release naming one of these
(or a host-less catch-all) could take production's traffic, onto another
release and another database. Keep in step with values-prod.yaml (ingress.hosts,
obs.host) and the Route 53 records in infra/environments/prod/main.tf.
*/ -}}
{{- define "collab.productionHosts" -}}collabeditor.com api.collabeditor.com obs.collabeditor.com{{- end -}}

{{- /*
collab.checkHost (dict "ns" .Release.Namespace "host" <host>) fails the render
when <host> may not be served from that namespace. Hosts are compared
lower-case and without a trailing dot, as DNS and Traefik compare them.
*/ -}}
{{- define "collab.checkHost" -}}
{{- $host := .host | toString | lower | trimSuffix "." -}}
{{- if not $host -}}
{{- fail (printf "route check (#250) in %s: an Ingress rule without a host catches every Host on the shared ALB; set ingress.hosts (a list). Only collab-prod has the host-less /healthz rule (ingress.healthCheckRoute)" .ns) -}}
{{- end -}}
{{- if ne .ns "collab-prod" -}}
{{- if contains "*" $host -}}
{{- fail (printf "route check (#250) in %s: wildcard host %q could cover production's hosts; outside collab-prod name exact hosts such as dev.collabeditor.com" .ns .host) -}}
{{- end -}}
{{- if or (eq $host "elb.amazonaws.com") (hasSuffix ".elb.amazonaws.com" $host) -}}
{{- fail (printf "route check (#250) in %s: %q is the shared ALB's DNS name, which only collab-prod may serve" .ns .host) -}}
{{- end -}}
{{- if has $host (splitList " " (include "collab.productionHosts" .)) -}}
{{- fail (printf "route check (#250) in %s: %q is a production host, which only collab-prod may serve" .ns .host) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- /*
Login and register limits (rateLimits, #183). In the collab-prod namespace
no count may be above production's value below and the window may not be
shorter than production's 15m (a shorter window lets more attempts through
per hour), whatever set them: values-prod.yaml, an overlay with or without
loadTest, a renamed copy of values-loadtest.yaml, or --set (#224). The
ceiling lives here, not in values, so only a reviewed change to this file
can move it. Same idea as the edge limit of #187. Keep in step with the
constants in backend/ratelimit.go and rateLimits in values.yaml.
*/ -}}
{{- define "collab.rateLimits.prodMax" -}}
{{- dict "loginPerUserIP" 5 "loginPerIP" 30 "loginPerUser" 10 "registerPerIP" 10 "windowSeconds" 900 | toJson -}}
{{- end -}}

{{- /*
collab.rateLimits.check fails the render on a count that is not a whole
number from 1 to 1000000 (what the server accepts, backend/ratelimit.go),
and in collab-prod on any limit looser than production's. In collab-prod the
window must be written in whole h, m and s (1h, 15m, 900s, 1h30m).
*/ -}}
{{- define "collab.rateLimits.check" -}}
{{- $limits := .Values.rateLimits -}}
{{- if not (kindIs "map" $limits) -}}
{{- fail "rateLimits must set window, loginPerUserIP, loginPerIP, loginPerUser and registerPerIP (#183)" -}}
{{- end -}}
{{- $prod := eq .Release.Namespace "collab-prod" -}}
{{- $max := include "collab.rateLimits.prodMax" . | fromJson -}}
{{- range $key := list "loginPerUserIP" "loginPerIP" "loginPerUser" "registerPerIP" -}}
{{- $v := get $limits $key -}}
{{- if not (or (kindIs "float64" $v) (kindIs "int64" $v) (kindIs "int" $v)) -}}
{{- fail (printf "rateLimits.%s must be a number, got %q" $key (toString $v)) -}}
{{- end -}}
{{- if or (lt (float64 $v) 1.0) (gt (float64 $v) 1000000.0) (ne (float64 $v) (float64 (int64 $v))) -}}
{{- fail (printf "rateLimits.%s must be a whole number from 1 to 1000000, got %v" $key $v) -}}
{{- end -}}
{{- if and $prod (gt (float64 $v) (float64 (get $max $key))) -}}
{{- fail (printf "rateLimits.%s=%v is above the production limit of %v and must not be deployed to collab-prod; raised login and register limits are for load tests outside collab-prod only (values-loadtest.yaml, #224)" $key (int64 $v) (get $max $key)) -}}
{{- end -}}
{{- end -}}
{{- if $prod -}}
{{- $w := toString (get $limits "window") -}}
{{- if or (not $w) (not (regexMatch "^([0-9]+h)?([0-9]+m)?([0-9]+s)?$" $w)) -}}
{{- fail (printf "rateLimits.window=%q: in collab-prod write the window in whole h, m and s, such as 15m (#224)" $w) -}}
{{- end -}}
{{- $unit := dict "h" 3600 "m" 60 "s" 1 -}}
{{- $seconds := 0 -}}
{{- range $part := regexFindAll "[0-9]+[hms]" $w -1 -}}
{{- $n := regexReplaceAll "[hms]$" $part "" | atoi -}}
{{- $seconds = add $seconds (mul $n (get $unit (regexReplaceAll "^[0-9]+" $part ""))) -}}
{{- end -}}
{{- if lt (int64 $seconds) (int64 (get $max "windowSeconds")) -}}
{{- fail (printf "rateLimits.window=%s is shorter than the production window of 15m and must not be deployed to collab-prod; a shorter window lets more login and register attempts through (#224)" $w) -}}
{{- end -}}
{{- end -}}
{{- end -}}
