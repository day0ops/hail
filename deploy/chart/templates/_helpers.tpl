{{/* Namespace for a ns key of app, infra or external. */}}
{{- define "hail.namespace" -}}
{{- if eq .ns "infra" -}}{{ .root.Values.namespaces.infra }}
{{- else if eq .ns "external" -}}{{ .root.Values.namespaces.external }}
{{- else -}}{{ .root.Release.Namespace }}
{{- end -}}
{{- end -}}

{{/* Pod selector labels. Args: dict svc (a services entry), name. */}}
{{- define "hail.selector" -}}
app: {{ .svc.app | default .name }}
{{- if .svc.version }}
version: {{ .svc.version }}
{{- end }}
{{- end -}}
