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
