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

{{/* A Secret key's existing value, or a random base64 value on first
install, kept stable on every later upgrade (same idiom as quoteKey).
Args: ns, name (the Secret), key, length (random char count, default 32). */}}
{{- define "hail.generatedSecretValue" -}}
{{- $existing := lookup "v1" "Secret" .ns .name -}}
{{- if $existing -}}
{{- index $existing.data .key -}}
{{- else -}}
{{- randAlphaNum (.length | default 32) | b64enc -}}
{{- end -}}
{{- end -}}
