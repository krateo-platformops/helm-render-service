{{/*
Expand the name of the chart.
*/}}
{{- define "blueprint-render-service.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "blueprint-render-service.fullname" -}}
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

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "blueprint-render-service.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "blueprint-render-service.labels" -}}
helm.sh/chart: {{ include "blueprint-render-service.chart" . }}
{{ include "blueprint-render-service.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "blueprint-render-service.selectorLabels" -}}
app.kubernetes.io/name: {{ include "blueprint-render-service.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Image reference honoring an optional global.imageRegistry override (host-only; repository paths
preserved). Canonical helper — identical across all Krateo charts.
*/}}
{{- define "krateo.image" -}}
{{- $g := .global | default dict -}}
{{- $registry := $g.imageRegistry | default .img.registry -}}
{{- $tag := .img.tag | default .defaultTag -}}
{{- if $registry -}}
{{- printf "%s/%s:%s" $registry .img.repository $tag -}}
{{- else -}}
{{- printf "%s:%s" .img.repository $tag -}}
{{- end -}}
{{- end -}}

{{/*
Fails unless the argument is an IPv4 or IPv6 range that shares no address with the
link-local ranges 169.254.0.0/16 and fe80::/10. Two ranges overlap when they agree in
the bits of the shorter prefix, so only the leading bits are compared.
*/}}
{{- define "blueprint-render-service.checkDestination" -}}
{{- $cidr := . | toString -}}
{{- $octet := "(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])" -}}
{{- $lead := 0 -}}{{- $linkLocal := 0 -}}{{- $width := 0 -}}
{{- if regexMatch (printf "^(%s\\.){3}%s/(3[0-2]|[12]?[0-9])$" $octet $octet) $cidr -}}
{{- $octets := splitList "." $cidr -}}
{{- $lead = add (mul (index $octets 0 | int64) 256) (index $octets 1 | int64) -}}
{{- $linkLocal = 43518 -}}{{- /* 169.254 */ -}}
{{- $width = 16 -}}
{{- else if regexMatch "^([0-9a-fA-F]{1,4}:|:)[0-9a-fA-F:]*/(12[0-8]|1[01][0-9]|[1-9]?[0-9])$" $cidr -}}
{{- $lead = div (printf "0x0%s" (splitList ":" $cidr | first) | int64) 64 -}}
{{- $linkLocal = 1018 -}}{{- /* the leading 10 bits of fe80 */ -}}
{{- $width = 10 -}}
{{- else -}}
{{- fail (printf "networkPolicy.extraChartDestinations: %q is not a CIDR such as 10.0.0.5/32 or fd00::5/128" $cidr) -}}
{{- end -}}
{{- $unit := 1 -}}
{{- range until (sub $width (min $width (splitList "/" $cidr | last | int64)) | int) -}}
{{- $unit = mul $unit 2 -}}
{{- end -}}
{{- if eq (div $lead $unit) (div $linkLocal $unit) -}}
{{- fail (printf "networkPolicy.extraChartDestinations: %q contains link-local addresses, which are never allowed; name the registry's own address or range" $cidr) -}}
{{- end -}}
{{- end }}
