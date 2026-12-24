// Package chart_test renders the Helm chart and checks invariants of its
// output. It needs helm on PATH, like make up.
package chart_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// riderHeaders are the identity headers only the gateway may set (spec 5.3).
var riderHeaders = []string{"x-rider-id", "x-rider-tier", "x-rider-guest"}

type filter struct {
	Type         string `json:"type"`
	ExtensionRef *struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"extensionRef"`
	RequestHeaderModifier *struct {
		Remove []string `json:"remove"`
	} `json:"requestHeaderModifier"`
	RequestRedirect *redirect `json:"requestRedirect"`
}

type redirect struct {
	Scheme     string `json:"scheme"`
	Port       int    `json:"port"`
	StatusCode int    `json:"statusCode"`
}

type parentRef struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	SectionName string `json:"sectionName"`
}

type httpRoute struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		ParentRefs []parentRef `json:"parentRefs"`
		Rules      []struct {
			Matches []struct {
				Path struct {
					Value string `json:"value"`
				} `json:"path"`
			} `json:"matches"`
			Filters     []filter `json:"filters"`
			BackendRefs []struct {
				Name string `json:"name"`
			} `json:"backendRefs"`
		} `json:"rules"`
	} `json:"spec"`
}

// render runs helm template on the chart with any extra flags in args. The
// output holds generated secrets, so it is never logged.
func render(t *testing.T, args ...string) []byte {
	t.Helper()
	out, err := helmTemplate(t, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// helmTemplate is render for charts that may fail; the error carries helm's
// stderr.
func helmTemplate(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm is required on PATH to render the chart")
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", append([]string{"template", "hail", ".", "--namespace", "rideshare"}, args...)...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("helm template: %w: %s", err, stderr.String())
	}
	return out.Bytes(), nil
}

// ofKind decodes every rendered manifest of kind into a T.
func ofKind[T any](t *testing.T, manifests []byte, kind string) []T {
	t.Helper()
	var out []T
	dec := utilyaml.NewDocumentDecoder(io.NopCloser(bytes.NewReader(manifests)))
	buf := make([]byte, 1<<20)
	var doc []byte
	for {
		n, err := dec.Read(buf)
		doc = append(doc, buf[:n]...)
		if errors.Is(err, io.ErrShortBuffer) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("split manifests: %v", err)
		}
		var meta struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatalf("decode manifest: %v", err)
		}
		if meta.Kind == kind {
			var v T
			if err := yaml.Unmarshal(doc, &v); err != nil {
				t.Fatalf("decode %s: %v", kind, err)
			}
			out = append(out, v)
		}
		doc = doc[:0]
	}
}

func routes(t *testing.T, manifests []byte) []httpRoute {
	t.Helper()
	return ofKind[httpRoute](t, manifests, "HTTPRoute")
}

// jwtPolicies are the TrafficPolicies that validate the rider JWT and set
// the rider headers from it (jwt.yaml). Other TrafficPolicies leave client
// headers alone.
var jwtPolicies = []string{"rider-jwt", "rider-jwt-ops"}

func hasJWT(fs []filter) bool {
	return slices.ContainsFunc(fs, func(f filter) bool {
		return f.Type == "ExtensionRef" && f.ExtensionRef != nil && f.ExtensionRef.Kind == "TrafficPolicy" &&
			slices.Contains(jwtPolicies, f.ExtensionRef.Name)
	})
}

func stripsRiderHeaders(fs []filter) bool {
	return slices.ContainsFunc(fs, func(f filter) bool {
		if f.Type != "RequestHeaderModifier" || f.RequestHeaderModifier == nil {
			return false
		}
		for _, h := range riderHeaders {
			if !slices.Contains(f.RequestHeaderModifier.Remove, h) {
				return false
			}
		}
		return true
	})
}

// TestPublicRulesStripRiderHeaders fails if a route rule without the JWT
// policy lets client-supplied rider headers through. JWT rules overwrite
// them from the token instead.
func TestPublicRulesStripRiderHeaders(t *testing.T) {
	public := 0
	for _, r := range routes(t, render(t)) {
		for _, rule := range r.Spec.Rules {
			if hasJWT(rule.Filters) {
				continue
			}
			public++
			if !stripsRiderHeaders(rule.Filters) {
				path := ""
				if len(rule.Matches) > 0 {
					path = rule.Matches[0].Path.Value
				}
				t.Errorf("HTTPRoute %s rule %q has no JWT policy and does not remove %v", r.Metadata.Name, path, riderHeaders)
			}
		}
	}
	if public == 0 {
		t.Fatal("no public route rules rendered; the check would pass vacuously")
	}
}

type authzPolicy struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Selector struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Action string `json:"action"`
		Rules  []struct {
			From []struct {
				Source policySource `json:"source"`
			} `json:"from"`
			To []struct {
				Operation struct {
					Ports []string `json:"ports"`
				} `json:"operation"`
			} `json:"to"`
		} `json:"rules"`
	} `json:"spec"`
}

type policySource struct {
	Principals    []string `json:"principals,omitempty"`
	NotPrincipals []string `json:"notPrincipals,omitempty"`
}

// l4Rule is one rule of a ztunnel-enforced policy: one source, and the
// ports it applies to (none means every port).
type l4Rule struct {
	Source policySource
	Ports  []string
}

// TestL4Locks checks the ztunnel policies that stop direct pod-IP calls:
// only the waypoint reaches history-service's admin port, and only ops-api
// and Prometheus reach the rogue.
func TestL4Locks(t *testing.T) {
	const prometheus = "cluster.local/ns/observability/sa/prometheus-server"
	cases := []struct {
		name, namespace, app, action string
		rules                        []l4Rule
	}{
		{
			name: "history-service-l4-admin", namespace: "rideshare", app: "history-service", action: "DENY",
			rules: []l4Rule{{Source: policySource{NotPrincipals: []string{"cluster.local/ns/rideshare/sa/waypoint"}}, Ports: []string{"9090"}}},
		},
		{
			name: "rogue-l4", namespace: "rogue", app: "rogue", action: "ALLOW",
			rules: []l4Rule{
				{Source: policySource{Principals: []string{"cluster.local/ns/rideshare/sa/ops-api"}}, Ports: []string{"8080"}},
				{Source: policySource{Principals: []string{prometheus}}, Ports: []string{"9102"}},
			},
		},
	}
	policies := ofKind[authzPolicy](t, render(t), "AuthorizationPolicy")
	for _, c := range cases {
		i := slices.IndexFunc(policies, func(p authzPolicy) bool { return p.Metadata.Name == c.name })
		if i < 0 {
			t.Errorf("no AuthorizationPolicy %s rendered", c.name)
			continue
		}
		p := policies[i]
		if p.Metadata.Namespace != c.namespace || p.Spec.Selector.MatchLabels["app"] != c.app || p.Spec.Action != c.action {
			t.Errorf("%s: namespace %q, app %q, action %q; want %q, %q, %q", c.name,
				p.Metadata.Namespace, p.Spec.Selector.MatchLabels["app"], p.Spec.Action, c.namespace, c.app, c.action)
		}
		var got []l4Rule
		for _, r := range p.Spec.Rules {
			var ports []string
			for _, to := range r.To {
				ports = append(ports, to.Operation.Ports...)
			}
			for _, from := range r.From {
				got = append(got, l4Rule{Source: from.Source, Ports: ports})
			}
		}
		if !reflect.DeepEqual(got, c.rules) {
			t.Errorf("%s rules:\n got %+v\nwant %+v", c.name, got, c.rules)
		}
	}
}

// TestTrustDomainReachesEveryPrincipal fails if a mesh identity ignores
// mesh.trustDomain: ztunnel would reject its callers on a cluster with
// another trust domain.
func TestTrustDomainReachesEveryPrincipal(t *testing.T) {
	east := render(t, "--set", "mesh.trustDomain=east.local")
	if !bytes.Contains(east, []byte("east.local/ns/")) {
		t.Error("mesh.trustDomain=east.local rendered no east.local principal")
	}
	if bytes.Contains(east, []byte("cluster.local/ns/")) {
		t.Error("mesh.trustDomain=east.local left a cluster.local principal")
	}
	if bytes.Contains(render(t), []byte("east.local")) {
		t.Error("default render mentions east.local")
	}
}

type backendConfigPolicy struct {
	Metadata struct {
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		TargetRefs []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"targetRefs"`
		CommonHTTPProtocolOptions struct {
			IdleTimeout string `json:"idleTimeout"`
		} `json:"commonHttpProtocolOptions"`
	} `json:"spec"`
}

// TestIngressDropsIdleOSRMConnectionsFirst checks the ingress gives up an
// idle OSRM connection before OSRM closes it. Otherwise a request sent as
// OSRM closes the connection fails with a 503.
func TestIngressDropsIdleOSRMConnectionsFirst(t *testing.T) {
	const osrmKeepAlive = 5 * time.Second
	for _, p := range ofKind[backendConfigPolicy](t, render(t), "BackendConfigPolicy") {
		for _, ref := range p.Spec.TargetRefs {
			if p.Metadata.Namespace != "rideshare-infra" || ref.Kind != "Service" || ref.Name != "osrm" {
				continue
			}
			idle, err := time.ParseDuration(p.Spec.CommonHTTPProtocolOptions.IdleTimeout)
			if err != nil {
				t.Fatalf("idle timeout: %v", err)
			}
			if idle <= 0 || idle >= osrmKeepAlive {
				t.Errorf("idle timeout %v, want under OSRM's %v", idle, osrmKeepAlive)
			}
			return
		}
	}
	t.Error("no BackendConfigPolicy targets the osrm Service")
}

type listener struct {
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Hostname string `json:"hostname"`
	TLS      *struct {
		Mode            string `json:"mode"`
		CertificateRefs []struct {
			Name string `json:"name"`
		} `json:"certificateRefs"`
	} `json:"tls"`
}

type gateway struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Listeners []listener `json:"listeners"`
	} `json:"spec"`
}

type servicePort struct {
	Port     int `json:"port"`
	NodePort int `json:"nodePort"`
}

type gatewayParameters struct {
	Spec struct {
		Kube struct {
			Service struct {
				Type             string            `json:"type"`
				ExtraAnnotations map[string]string `json:"extraAnnotations"`
				Ports            []servicePort     `json:"ports"`
			} `json:"service"`
		} `json:"kube"`
	} `json:"spec"`
}

type certificate struct {
	Spec struct {
		SecretName string   `json:"secretName"`
		DNSNames   []string `json:"dnsNames"`
		IssuerRef  struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"issuerRef"`
	} `json:"spec"`
}

func ingressListeners(t *testing.T, manifests []byte) []listener {
	t.Helper()
	for _, g := range ofKind[gateway](t, manifests, "Gateway") {
		if g.Metadata.Name == "ingress" {
			return g.Spec.Listeners
		}
	}
	t.Fatal("no ingress Gateway rendered")
	return nil
}

func ingressParameters(t *testing.T, manifests []byte) gatewayParameters {
	t.Helper()
	params := ofKind[gatewayParameters](t, manifests, "GatewayParameters")
	if len(params) != 1 {
		t.Fatalf("%d GatewayParameters rendered, want 1", len(params))
	}
	return params[0]
}

// ingressSections maps each HTTPRoute attached to the ingress to the
// listeners it names; "" means all of them.
func ingressSections(t *testing.T, manifests []byte) map[string][]string {
	t.Helper()
	sections := map[string][]string{}
	for _, r := range routes(t, manifests) {
		for _, ref := range r.Spec.ParentRefs {
			if ref.Name == "ingress" && (ref.Kind == "" || ref.Kind == "Gateway") {
				sections[r.Metadata.Name] = append(sections[r.Metadata.Name], ref.SectionName)
			}
		}
	}
	return sections
}

// TestIngressDefaultsUnchanged pins the laptop ingress: plain HTTP for any
// host on the node port kind maps to localhost:8080.
func TestIngressDefaultsUnchanged(t *testing.T) {
	out := render(t)
	want := []listener{{Name: "http", Port: 80, Protocol: "HTTP"}}
	if got := ingressListeners(t, out); !reflect.DeepEqual(got, want) {
		t.Errorf("listeners %+v, want %+v", got, want)
	}
	svc := ingressParameters(t, out).Spec.Kube.Service
	if svc.Type != "NodePort" || !slices.Equal(svc.Ports, []servicePort{{Port: 80, NodePort: 30080}}) {
		t.Errorf("service type %q, ports %+v; want NodePort 30080 for port 80", svc.Type, svc.Ports)
	}
	if n := len(ofKind[certificate](t, out, "Certificate")); n != 0 {
		t.Errorf("%d Certificates rendered, want none", n)
	}
	if got, want := ingressSections(t, out), map[string][]string{"ingress-routes": {""}}; !reflect.DeepEqual(got, want) {
		t.Errorf("ingress routes %v, want %v", got, want)
	}
}

// TestIngressTLS checks the public ingress: browsers get HTTPS and a
// redirect to it, while in-cluster callers keep plain HTTP on the Service
// name.
func TestIngressTLS(t *testing.T) {
	const annotation = "service.beta.kubernetes.io/aws-load-balancer-scheme"
	out := render(t,
		"--set", "keycloak.publicURL=https://hail.example.com",
		"--set", "gateway.tls.enabled=true",
		"--set", "gateway.tls.clusterIssuer=letsencrypt-dns",
		"--set", "gateway.service.type=LoadBalancer",
		"--set", "gateway.service.annotations."+strings.ReplaceAll(annotation, ".", `\.`)+"=internet-facing",
	)

	listeners := ingressListeners(t, out)
	if len(listeners) != 3 {
		t.Fatalf("%d listeners, want 3: %+v", len(listeners), listeners)
	}
	tls := listeners[2].TLS
	if tls == nil || tls.Mode != "Terminate" || len(tls.CertificateRefs) != 1 ||
		tls.CertificateRefs[0].Name != "ingress-tls" {
		t.Errorf("https listener TLS %+v, want Terminate with Secret ingress-tls", tls)
	}
	listeners[2].TLS = nil
	wantListeners := []listener{
		{Name: "http", Port: 80, Protocol: "HTTP", Hostname: "ingress.rideshare"},
		{Name: "redirect", Port: 80, Protocol: "HTTP", Hostname: "hail.example.com"},
		{Name: "https", Port: 443, Protocol: "HTTPS", Hostname: "hail.example.com"},
	}
	if !reflect.DeepEqual(listeners, wantListeners) {
		t.Errorf("listeners %+v, want %+v", listeners, wantListeners)
	}

	wantSections := map[string][]string{"ingress-routes": {"http", "https"}, "ingress-redirect": {"redirect"}}
	if got := ingressSections(t, out); !reflect.DeepEqual(got, wantSections) {
		t.Errorf("ingress routes %v, want %v", got, wantSections)
	}
	checkRedirect(t, out, redirect{Scheme: "https", StatusCode: 301})

	certs := ofKind[certificate](t, out, "Certificate")
	if len(certs) != 1 {
		t.Fatalf("%d Certificates, want 1", len(certs))
	}
	spec := certs[0].Spec
	if spec.SecretName != "ingress-tls" || !slices.Equal(spec.DNSNames, []string{"hail.example.com"}) ||
		spec.IssuerRef.Kind != "ClusterIssuer" || spec.IssuerRef.Name != "letsencrypt-dns" {
		t.Errorf("Certificate %+v, want hail.example.com in ingress-tls from ClusterIssuer letsencrypt-dns", spec)
	}

	svc := ingressParameters(t, out).Spec.Kube.Service
	if svc.Type != "LoadBalancer" || svc.ExtraAnnotations[annotation] != "internet-facing" {
		t.Errorf("service type %q, annotations %v; want LoadBalancer with %s", svc.Type, svc.ExtraAnnotations, annotation)
	}
	if len(svc.Ports) != 0 {
		t.Errorf("service ports %+v, want none: they only pin node ports", svc.Ports)
	}
}

// TestIngressTLSOnAnotherPort checks a public URL with a port: the listeners
// match on the bare hostname, the redirect goes to the port, and without an
// issuer the Secret is left to the installer.
func TestIngressTLSOnAnotherPort(t *testing.T) {
	out := render(t,
		"--set", "keycloak.publicURL=https://hail.localtest.me:8443",
		"--set", "gateway.tls.enabled=true",
	)
	for _, l := range ingressListeners(t, out)[1:] {
		if l.Hostname != "hail.localtest.me" {
			t.Errorf("listener %s hostname %q, want hail.localtest.me", l.Name, l.Hostname)
		}
	}
	checkRedirect(t, out, redirect{Scheme: "https", Port: 8443, StatusCode: 301})
	if n := len(ofKind[certificate](t, out, "Certificate")); n != 0 {
		t.Errorf("%d Certificates without a ClusterIssuer, want none", n)
	}
}

// checkRedirect checks ingress-redirect does nothing but redirect.
func checkRedirect(t *testing.T, manifests []byte, want redirect) {
	t.Helper()
	for _, r := range routes(t, manifests) {
		if r.Metadata.Name != "ingress-redirect" {
			continue
		}
		if len(r.Spec.Rules) != 1 {
			t.Fatalf("%d redirect rules, want 1", len(r.Spec.Rules))
		}
		rule := r.Spec.Rules[0]
		if len(rule.Matches) != 0 || len(rule.BackendRefs) != 0 || len(rule.Filters) != 1 {
			t.Fatalf("redirect rule %+v, want one filter for every path and no backend", rule)
		}
		if got := rule.Filters[0].RequestRedirect; got == nil || *got != want {
			t.Errorf("redirect %+v, want %+v", got, want)
		}
		return
	}
	t.Error("no ingress-redirect HTTPRoute rendered")
}

// TestIngressTLSNeedsHTTPSURL checks a TLS ingress refuses a plain-http
// public URL, which would give tokens an issuer browsers never reach.
func TestIngressTLSNeedsHTTPSURL(t *testing.T) {
	const want = "gateway.tls.enabled needs an https keycloak.publicURL"
	_, err := helmTemplate(t, "--set", "gateway.tls.enabled=true", "--set", "keycloak.publicURL=http://hail.example.com")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("render error %v, want %q", err, want)
	}
}

// TestKeycloakAdminHidden checks exposeAdmin=false routes only the hail
// realm and theme assets to Keycloak.
func TestKeycloakAdminHidden(t *testing.T) {
	cases := []struct {
		exposeAdmin string
		want        []string
	}{
		{"true", []string{"/auth"}},
		{"false", []string{"/auth/realms/hail", "/auth/resources"}},
	}
	for _, c := range cases {
		t.Run("exposeAdmin="+c.exposeAdmin, func(t *testing.T) {
			var got []string
			for _, r := range routes(t, render(t, "--set", "keycloak.exposeAdmin="+c.exposeAdmin)) {
				for _, rule := range r.Spec.Rules {
					toKeycloak := false
					for _, b := range rule.BackendRefs {
						toKeycloak = toKeycloak || b.Name == "keycloak"
					}
					for _, m := range rule.Matches {
						if toKeycloak || strings.HasPrefix(m.Path.Value, "/auth") {
							got = append(got, m.Path.Value)
						}
					}
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("Keycloak paths %v, want %v", got, c.want)
			}
		})
	}
}
