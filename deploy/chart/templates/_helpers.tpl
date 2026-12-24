{{/* Namespace for a ns key of app, infra, external or rogue. */}}
{{- define "hail.namespace" -}}
{{- if eq .ns "infra" -}}{{ .root.Values.namespaces.infra }}
{{- else if eq .ns "external" -}}{{ .root.Values.namespaces.external }}
{{- else if eq .ns "rogue" -}}{{ .root.Values.namespaces.rogue }}
{{- else -}}{{ .root.Release.Namespace }}
{{- end -}}
{{- end -}}

{{/* A workload's mesh identity, <trustDomain>/ns/<ns>/sa/<sa>. Args: dict
root (the root context), ns (a namespace name), sa. */}}
{{- define "hail.principal" -}}
{{ .root.Values.mesh.trustDomain }}/ns/{{ .ns }}/sa/{{ .sa }}
{{- end -}}

{{/* The platform Prometheus server's mesh identity. Args: the root
context. */}}
{{- define "hail.prometheusPrincipal" -}}
{{- include "hail.principal" (dict "root" . "ns" .Values.prometheus.namespace "sa" .Values.prometheus.serviceAccount) -}}
{{- end -}}

{{/* Pod selector labels. Args: dict svc (a services entry), name. */}}
{{- define "hail.selector" -}}
app: {{ .svc.app | default .name }}
{{- if .svc.version }}
version: {{ .svc.version }}
{{- end }}
{{- end -}}

{{/* A data image's reference. Its tag is a content hash, so appVersion can't
stand in for it. Args: dict name (the values key), image. */}}
{{- define "hail.dataImage" -}}
{{- $tag := required (printf "%s.image.tag is required. Only the published chart has it built in. From a checkout, use make up, or set it to the output of hack/data-tag.sh" .name) .image.tag -}}
{{ .image.repository }}:{{ $tag }}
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

{{/* The outside-world stubs' certificate SANs, sorted and comma-joined.
Args: the root context. */}}
{{- define "hail.stubSANs" -}}
{{- $ext := .Values.namespaces.external -}}
{{- list "api.paystub.example" "exfil.example" (printf "payment-provider.%s.svc.cluster.local" $ext) (printf "exfil-sink.%s.svc.cluster.local" $ext) | sortAlpha | join "," -}}
{{- end -}}

{{/* The outside-world stubs' demo CA and server certificate as YAML of
base64 values (ca.crt, tls.crt, tls.key). The stub-tls Secret's existing
data is kept on upgrade while its hail.demo/sans annotation matches
hail.stubSANs (same idiom as hail.generatedSecretValue); otherwise, as on
first install, a new CA and certificate are generated. Args: the root
context. */}}
{{- define "hail.stubTLS" -}}
{{- $sans := include "hail.stubSANs" . -}}
{{- $existing := lookup "v1" "Secret" .Values.namespaces.external "stub-tls" -}}
{{- if and $existing (eq (dig "metadata" "annotations" "hail.demo/sans" "" $existing) $sans) -}}
ca.crt: {{ index $existing.data "ca.crt" }}
tls.crt: {{ index $existing.data "tls.crt" }}
tls.key: {{ index $existing.data "tls.key" }}
{{- else -}}
{{- $ca := genCA "hail-stub-ca" 3650 -}}
{{- $sanList := list -}}
{{- range splitList "," $sans }}{{ $sanList = append $sanList . }}{{ end -}}
{{- $cert := genSignedCert "api.paystub.example" nil $sanList 3650 $ca -}}
ca.crt: {{ $ca.Cert | b64enc }}
tls.crt: {{ $cert.Cert | b64enc }}
tls.key: {{ $cert.Key | b64enc }}
{{- end -}}
{{- end -}}

{{/* The ingress filter that drops client-supplied rider headers on a public
rule (spec 5.3). JWT rules need none: rider-jwt sets these headers from the
token, overwriting whatever the client sent. */}}
{{- define "hail.stripRiderHeaders" -}}
- type: RequestHeaderModifier
  requestHeaderModifier:
    remove: [x-rider-id, x-rider-tier, x-rider-guest]
{{- end -}}

{{/* The host browsers use, without the port. Only a TLS ingress needs it, so
it fails unless keycloak.publicURL is https. Args: the root context. */}}
{{- define "hail.publicHostname" -}}
{{- $url := urlParse .Values.keycloak.publicURL -}}
{{- if ne $url.scheme "https" -}}
{{- fail "gateway.tls.enabled needs an https keycloak.publicURL" -}}
{{- end -}}
{{- $url.hostname -}}
{{- end -}}

{{/* The realm settings the reconcile Job applies too, as JSON. The realm import and
keycloak-reconcile.yaml both use them. Args: the root context. */}}
{{- define "hail.realmSettings" -}}
{{- dict "displayName" "Hail" "loginTheme" "hail" | toJson -}}
{{- end -}}

{{/* The hail-web client settings the reconcile Job applies too, like
hail.realmSettings. Args: the root context. */}}
{{- define "hail.webClientSettings" -}}
{{- $url := .Values.keycloak.publicURL -}}
{{- dict "redirectUris" (list (printf "%s/*" $url)) "webOrigins" (list $url) | toJson -}}
{{- end -}}
