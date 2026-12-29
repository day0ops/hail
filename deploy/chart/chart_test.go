// Package chart_test renders the Helm chart and checks invariants of its
// output. It needs helm on PATH, like make up.
package chart_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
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
// stderr. It sets the data image tags, as every install does.
func helmTemplate(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	tags := []string{"--set", "osrm.image.tag=data-test", "--set", "placesData.image.tag=data-test"}
	return helmTemplateChart(t, ".", append(tags, args...)...)
}

// helmTemplateChart is helmTemplate for the chart in dir.
func helmTemplateChart(t *testing.T, dir string, args ...string) ([]byte, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm is required on PATH to render the chart")
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", append([]string{"template", "hail", dir, "--namespace", "rideshare"}, args...)...)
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

// TestKeycloakAdminHidden checks only the hail realm and theme assets are
// routed to Keycloak by default, while the laptop routes all of it.
func TestKeycloakAdminHidden(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"chart default", nil, []string{"/auth/realms/hail", "/auth/resources"}},
		{"laptop", []string{"--values", localValues}, []string{"/auth"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, r := range routes(t, render(t, c.args...)) {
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

// localValues are the laptop's values; they fix the passwords and expose the
// Keycloak admin console. Only hack/up.sh passes them.
const localValues = "../platform/local-values.yaml"

// installedKeys are the keycloak-credentials keys that must match the realm
// Keycloak imported.
var installedKeys = []string{"SIM_RIDER_PASSWORD", "FIXTURE_PASSWORD", "REALM_SIGNING_KEY", "REALM_SIGNING_CERT"}

type secret struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Data map[string][]byte `json:"data"`
}

// secretData returns the data of the Secret name in namespace.
func secretData(t *testing.T, manifests []byte, namespace, name string) map[string][]byte {
	t.Helper()
	for _, s := range ofKind[secret](t, manifests, "Secret") {
		if s.Metadata.Namespace == namespace && s.Metadata.Name == name {
			return s.Data
		}
	}
	t.Fatalf("no Secret %s/%s rendered", namespace, name)
	return nil
}

func keycloakSecret(t *testing.T, manifests []byte) map[string][]byte {
	t.Helper()
	return secretData(t, manifests, "rideshare-infra", "keycloak-credentials")
}

// localPasswords returns the passwords in localValues.
func localPasswords(t *testing.T) (simRider, fixture string) {
	t.Helper()
	data, err := os.ReadFile(localValues)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Keycloak struct {
			ExposeAdmin   bool `json:"exposeAdmin"`
			TestPasswords struct {
				SimRider string `json:"simRider"`
				Fixture  string `json:"fixture"`
			} `json:"testPasswords"`
		} `json:"keycloak"`
	}
	if err := yaml.UnmarshalStrict(data, &v); err != nil {
		t.Fatalf("decode %s: %v", localValues, err)
	}
	simRider, fixture = v.Keycloak.TestPasswords.SimRider, v.Keycloak.TestPasswords.Fixture
	if simRider == "" || fixture == "" {
		t.Fatalf("%s does not set both keycloak.testPasswords", localValues)
	}
	return simRider, fixture
}

type configMap struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// realmJSON returns the realm import from its ConfigMap.
func realmJSON(t *testing.T, manifests []byte) string {
	t.Helper()
	for _, c := range ofKind[configMap](t, manifests, "ConfigMap") {
		if c.Metadata.Name == "keycloak-realm" {
			return c.Data["hail-realm.json"]
		}
	}
	t.Fatal("no keycloak-realm ConfigMap rendered")
	return ""
}

// TestRealmConfigMapHasNoSecrets checks the realm ConfigMap holds only
// placeholders, and that the init container fills in every one of them.
func TestRealmConfigMapHasNoSecrets(t *testing.T) {
	for name, args := range map[string][]string{"generated": nil, "fixed": {"--values", localValues}} {
		t.Run(name, func(t *testing.T) {
			manifests := render(t, args...)
			realm := realmJSON(t, manifests)
			if strings.Contains(realm, "PRIVATE KEY") {
				t.Error("the realm ConfigMap holds a private key")
			}
			for key, value := range keycloakSecret(t, manifests) {
				if strings.Contains(realm, string(value)) {
					t.Errorf("the realm ConfigMap holds %s", key)
				}
			}
			want := []string{"FIXTURE_PASSWORD", "HAIL_ADMIN_CLIENT_SECRET", "HAIL_JOIN_CLIENT_SECRET", "REALM_SIGNING_CERT", "REALM_SIGNING_KEY", "SIM_RIDER_PASSWORD"}
			placeholders := map[string]bool{}
			for _, m := range regexp.MustCompile(`"REPLACED-BY-RENDER-REALM:(\w+)"`).FindAllStringSubmatch(realm, -1) {
				placeholders[m[1]] = true
				if !bytes.Contains(manifests, []byte("strenv("+m[1]+")")) {
					t.Errorf("render-realm does not fill in %s", m[1])
				}
			}
			if got := slices.Sorted(maps.Keys(placeholders)); !slices.Equal(got, want) {
				t.Errorf("realm placeholders %v, want %v", got, want)
			}
		})
	}
}

// TestPasswordsGeneratedByDefault checks a default install has random
// passwords and a working key pair, and that Keycloak and rider-simulator
// agree on the simulated riders' password.
func TestPasswordsGeneratedByDefault(t *testing.T) {
	manifests := render(t)
	creds := keycloakSecret(t, manifests)
	sim, fixture := creds["SIM_RIDER_PASSWORD"], creds["FIXTURE_PASSWORD"]
	if len(sim) != 32 || len(fixture) != 32 {
		t.Errorf("password lengths %d and %d, want 32", len(sim), len(fixture))
	}
	if bytes.Equal(sim, fixture) {
		t.Error("both passwords are the same")
	}
	if _, err := tls.X509KeyPair(creds["REALM_SIGNING_CERT"], creds["REALM_SIGNING_KEY"]); err != nil {
		t.Error("the signing key and certificate are not a pair")
	}
	again := keycloakSecret(t, render(t))
	for _, key := range installedKeys {
		if bytes.Equal(creds[key], again[key]) {
			t.Errorf("%s is the same in two installs", key)
		}
	}
	checkSimulatorPassword(t, manifests)
}

// checkSimulatorPassword checks rider-simulator reads its password from a
// Secret that matches Keycloak's.
func checkSimulatorPassword(t *testing.T, manifests []byte) {
	t.Helper()
	sim := secretData(t, manifests, "rideshare", "rider-simulator-credentials")["KEYCLOAK_SIM_PASSWORD"]
	if len(sim) == 0 || !bytes.Equal(sim, keycloakSecret(t, manifests)["SIM_RIDER_PASSWORD"]) {
		t.Error("rider-simulator's password differs from Keycloak's")
	}
}

// TestLocalValuesFixPasswords checks the laptop keeps its known passwords.
func TestLocalValuesFixPasswords(t *testing.T) {
	sim, fixture := localPasswords(t)
	manifests := render(t, "--values", localValues)
	creds := keycloakSecret(t, manifests)
	if string(creds["SIM_RIDER_PASSWORD"]) != sim || string(creds["FIXTURE_PASSWORD"]) != fixture {
		t.Errorf("the Secret does not hold the passwords in %s", localValues)
	}
	checkSimulatorPassword(t, manifests)
}

// TestPackageHasNoCredentials checks the published chart carries no private
// key and none of the laptop's passwords.
func TestPackageHasNoCredentials(t *testing.T) {
	sim, fixture := localPasswords(t)
	dir := t.TempDir()
	if out, err := exec.Command("helm", "package", ".", "--destination", dir).CombinedOutput(); err != nil {
		t.Fatalf("helm package: %v: %s", err, out)
	}
	archives, err := filepath.Glob(filepath.Join(dir, "*.tgz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("packaged charts: %v, %v", archives, err)
	}
	f, err := os.Open(archives[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	for files, tr := 0, tar.NewReader(gz); ; files++ {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if files == 0 {
				t.Fatal("the package is empty")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		for what, value := range map[string]string{"a private key": "PRIVATE KEY", "the simRider password": sim, "the fixture password": fixture} {
			if bytes.Contains(data, []byte(value)) {
				t.Errorf("%s holds %s", header.Name, what)
			}
		}
	}
}

// renderUpgrade renders the realm template as an upgrade of an install whose
// keycloak-credentials Secret holds installed. A stub API server answers the
// template's lookup, which helm template alone leaves empty.
func renderUpgrade(t *testing.T, installed map[string][]byte, args ...string) ([]byte, error) {
	t.Helper()
	reply := func(body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/version", reply(map[string]string{"major": "1", "minor": "34", "gitVersion": "v1.34.0"}))
	mux.HandleFunc("/api", reply(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}}))
	mux.HandleFunc("/apis", reply(map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{}}))
	mux.HandleFunc("/api/v1", reply(map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []map[string]any{
		{"name": "secrets", "kind": "Secret", "namespaced": true, "verbs": []string{"get"}},
		{"name": "configmaps", "kind": "ConfigMap", "namespaced": true, "verbs": []string{"get"}},
	}}))
	mux.HandleFunc("/api/v1/namespaces/rideshare-infra/secrets/keycloak-credentials", reply(map[string]any{
		"kind": "Secret", "apiVersion": "v1", "data": installed,
		"metadata": map[string]any{"name": "keycloak-credentials", "namespace": "rideshare-infra"},
	}))
	server := httptest.NewServer(mux)
	defer server.Close()

	// Only the realm template, so the stub needs to know only its two kinds.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"values.yaml", "templates/_helpers.tpl", "templates/keycloak-realm.yaml"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Chart.yaml"), []byte("apiVersion: v2\nname: hail\nversion: 0.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	kubeconfig := filepath.Join(dir, "kubeconfig")
	config := fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "stub",
"clusters": [{"name": "stub", "cluster": {"server": %q}}],
"contexts": [{"name": "stub", "context": {"cluster": "stub", "user": ""}}]}`, server.URL)
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return helmTemplateChart(t, dir, append([]string{"--kubeconfig", kubeconfig, "--dry-run=server", "--is-upgrade", "--disable-openapi-validation"}, args...)...)
}

// TestUpgradeKeepsCredentials checks an upgrade keeps every credential
// Keycloak imported, in both namespaces.
func TestUpgradeKeepsCredentials(t *testing.T) {
	for name, args := range map[string][]string{"generated": nil, "fixed": {"--values", localValues}} {
		t.Run(name, func(t *testing.T) {
			installed := keycloakSecret(t, render(t, args...))
			upgraded, err := renderUpgrade(t, installed, args...)
			if err != nil {
				t.Fatal(err)
			}
			got := keycloakSecret(t, upgraded)
			for key, value := range installed {
				if !bytes.Equal(got[key], value) {
					t.Errorf("the upgrade changed %s", key)
				}
			}
			checkSimulatorPassword(t, upgraded)
		})
	}
}

// TestUpgradeRefusesStaleRealm checks an upgrade that cannot match the
// imported realm fails with the way out, instead of breaking sign-in.
func TestUpgradeRefusesStaleRealm(t *testing.T) {
	installed := keycloakSecret(t, render(t))
	fails := func(t *testing.T, want string, installed map[string][]byte, args ...string) {
		t.Helper()
		_, err := renderUpgrade(t, installed, args...)
		if err == nil {
			t.Fatal("the upgrade rendered, want a failure")
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want it to contain %q", err, want)
		}
	}
	for _, key := range installedKeys {
		t.Run("no "+key, func(t *testing.T) {
			old := maps.Clone(installed)
			delete(old, key)
			fails(t, "make down && make up", old)
		})
	}
	for _, name := range []string{"simRider", "fixture"} {
		t.Run("changed "+name, func(t *testing.T) {
			value := "keycloak.testPasswords." + name
			fails(t, value+" differs from the installed password", installed, "--set", value+"=another")
		})
	}
}

type hookJob struct {
	Metadata struct {
		Name        string            `json:"name"`
		Namespace   string            `json:"namespace"`
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec struct {
				ServiceAccountName string `json:"serviceAccountName"`
				Containers         []struct {
					Command []string `json:"command"`
					Env     []struct {
						Name      string `json:"name"`
						Value     string `json:"value"`
						ValueFrom struct {
							SecretKeyRef struct {
								Name string `json:"name"`
								Key  string `json:"key"`
							} `json:"secretKeyRef"`
						} `json:"valueFrom"`
					} `json:"env"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// reconcileJob returns the hook that updates the realm after an upgrade or a
// rollback.
func reconcileJob(t *testing.T, manifests []byte) hookJob {
	t.Helper()
	jobs := ofKind[hookJob](t, manifests, "Job")
	i := slices.IndexFunc(jobs, func(j hookJob) bool { return j.Metadata.Name == "keycloak-reconcile" })
	if i < 0 {
		t.Fatal("no keycloak-reconcile Job rendered")
	}
	return jobs[i]
}

// TestRealmReconcileJob checks the hook sets what the realm import
// sets, and only the realm settings and the hail-web fields that follow the
// chart.
func TestRealmReconcileJob(t *testing.T) {
	const publicURL = "https://hail.example.com"
	manifests := render(t, "--set", "keycloak.publicURL="+publicURL)
	job := reconcileJob(t, manifests)
	if hook := job.Metadata.Annotations["helm.sh/hook"]; hook != "post-upgrade,post-rollback" {
		t.Errorf("hook %q, want post-upgrade,post-rollback", hook)
	}
	container := job.Spec.Template.Spec.Containers[0]
	env := map[string]string{}
	passwordFromSecret := false
	for _, e := range container.Env {
		env[e.Name] = e.Value
		ref := e.ValueFrom.SecretKeyRef
		if e.Name == "KC_CLI_PASSWORD" && ref.Name == "keycloak-credentials" && ref.Key == "KEYCLOAK_ADMIN_PASSWORD" {
			passwordFromSecret = true
		}
	}
	if !passwordFromSecret || strings.Contains(strings.Join(container.Command, " "), "--password") {
		t.Error("the admin password must reach kcadm.sh only through KC_CLI_PASSWORD, from the Secret")
	}

	decode := func(what, text string) map[string]any {
		t.Helper()
		var v map[string]any
		if err := json.Unmarshal([]byte(text), &v); err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		return v
	}
	realm := decode("the realm import", realmJSON(t, manifests))
	webClient := map[string]any{}
	for _, c := range realm["clients"].([]any) {
		if c := c.(map[string]any); c["clientId"] == "hail-web" {
			webClient = c
		}
	}
	for _, c := range []struct {
		name           string
		imported, want map[string]any
	}{
		{"REALM_SETTINGS", realm, map[string]any{"displayName": "Hail", "loginTheme": "hail"}},
		{"WEB_CLIENT_SETTINGS", webClient, map[string]any{"redirectUris": []any{publicURL + "/*"}, "webOrigins": []any{publicURL}}},
	} {
		if got := decode(c.name, env[c.name]); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
		for key, value := range c.want {
			if !reflect.DeepEqual(c.imported[key], value) {
				t.Errorf("the realm import has %s %v, want %v", key, c.imported[key], value)
			}
		}
	}
}

// TestZeroTrustAdmitsReconcileJob checks an upgrade still reaches Keycloak
// while the zero-trust scenario is applied.
func TestZeroTrustAdmitsReconcileJob(t *testing.T) {
	job := reconcileJob(t, render(t))
	policy, err := os.ReadFile("../scenarios/zero-trust/keycloak.yaml")
	if err != nil {
		t.Fatal(err)
	}
	principal := "{{ .TrustDomain }}/ns/{{ .InfraNamespace }}/sa/" + job.Spec.Template.Spec.ServiceAccountName + "\n"
	if job.Metadata.Namespace != "rideshare-infra" || !bytes.Contains(policy, []byte(principal)) {
		t.Errorf("zero-trust does not admit %q to Keycloak", strings.TrimSpace(principal))
	}
}

type tracingPolicy struct {
	Spec struct {
		Default struct {
			HTTPSettings struct {
				Tracing struct {
					Provider struct {
						OpenTelemetry struct {
							GRPCService struct {
								BackendRef backendRef `json:"backendRef"`
							} `json:"grpcService"`
						} `json:"openTelemetry"`
					} `json:"provider"`
				} `json:"tracing"`
			} `json:"httpSettings"`
		} `json:"default"`
	} `json:"spec"`
}

type backendRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Port      int    `json:"port"`
}

type grantSubject struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type referenceGrant struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		From []grantSubject `json:"from"`
		To   []grantSubject `json:"to"`
	} `json:"spec"`
}

// TestTracingBackend checks the ingress sends spans to the configured
// backend and that a ReferenceGrant in its namespace allows it.
func TestTracingBackend(t *testing.T) {
	for _, c := range []struct {
		args []string
		want backendRef
	}{
		{nil, backendRef{Name: "jaeger", Namespace: "observability", Port: 4317}},
		{
			[]string{"--set", "tracing.backend.name=opentelemetry-collector-traces", "--set", "tracing.backend.namespace=telemetry"},
			backendRef{Name: "opentelemetry-collector-traces", Namespace: "telemetry", Port: 4317},
		},
	} {
		out := render(t, c.args...)
		policies := ofKind[tracingPolicy](t, out, "ListenerPolicy")
		if len(policies) != 1 {
			t.Fatalf("%d ListenerPolicies rendered, want 1", len(policies))
		}
		if got := policies[0].Spec.Default.HTTPSettings.Tracing.Provider.OpenTelemetry.GRPCService.BackendRef; got != c.want {
			t.Errorf("tracing backend %+v, want %+v", got, c.want)
		}
		grants := ofKind[referenceGrant](t, out, "ReferenceGrant")
		i := slices.IndexFunc(grants, func(g referenceGrant) bool { return g.Metadata.Name == "allow-hail-tracing" })
		if i < 0 {
			t.Fatal("no ReferenceGrant allow-hail-tracing rendered")
		}
		g := grants[i]
		if g.Metadata.Namespace != c.want.Namespace {
			t.Errorf("allow-hail-tracing in namespace %q, want %q", g.Metadata.Namespace, c.want.Namespace)
		}
		from := []grantSubject{{Group: "gateway.kgateway.dev", Kind: "ListenerPolicy", Namespace: "rideshare"}}
		to := []grantSubject{{Kind: "Service", Name: c.want.Name}}
		if !slices.Equal(g.Spec.From, from) || !slices.Equal(g.Spec.To, to) {
			t.Errorf("ReferenceGrant from %+v to %+v, want from %+v to %+v", g.Spec.From, g.Spec.To, from, to)
		}
	}
}

type podMonitor struct {
	Metadata struct {
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		NamespaceSelector struct {
			MatchNames []string `json:"matchNames"`
		} `json:"namespaceSelector"`
		Selector struct {
			MatchLabels      map[string]string `json:"matchLabels"`
			MatchExpressions []struct {
				Key      string `json:"key"`
				Operator string `json:"operator"`
			} `json:"matchExpressions"`
		} `json:"selector"`
		PodTargetLabels     []string `json:"podTargetLabels"`
		PodMetricsEndpoints []struct {
			Port        string `json:"port"`
			Path        string `json:"path"`
			Interval    string `json:"interval"`
			HonorLabels bool   `json:"honorLabels"`
		} `json:"podMetricsEndpoints"`
	} `json:"spec"`
}

type deployment struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Metadata struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Ports []struct {
						Name          string `json:"name"`
						ContainerPort int    `json:"containerPort"`
					} `json:"ports"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// TestPodMonitor checks the PodMonitor scrapes exactly the pods the laptop's
// Prometheus finds by annotation, and keeps the app's own labels as it does.
func TestPodMonitor(t *testing.T) {
	if n := len(ofKind[podMonitor](t, render(t), "PodMonitor")); n != 0 {
		t.Errorf("%d PodMonitors rendered by default, want none", n)
	}
	out := render(t, "--set", "prometheus.podMonitor.enabled=true")
	monitors := ofKind[podMonitor](t, out, "PodMonitor")
	if len(monitors) != 1 {
		t.Fatalf("%d PodMonitors rendered, want 1", len(monitors))
	}
	m := monitors[0]
	if m.Metadata.Namespace != "rideshare" {
		t.Errorf("namespace %q, want rideshare", m.Metadata.Namespace)
	}
	namespaces := m.Spec.NamespaceSelector.MatchNames
	if want := []string{"rideshare", "external", "rogue"}; !slices.Equal(namespaces, want) {
		t.Errorf("namespaces %v, want %v", namespaces, want)
	}
	if want := []string{"app", "version"}; !slices.Equal(m.Spec.PodTargetLabels, want) {
		t.Errorf("podTargetLabels %v, want %v", m.Spec.PodTargetLabels, want)
	}
	if len(m.Spec.PodMetricsEndpoints) != 1 {
		t.Fatalf("%d endpoints, want 1", len(m.Spec.PodMetricsEndpoints))
	}
	e := m.Spec.PodMetricsEndpoints[0]
	if e.Port != "metrics" || e.Path != "/metrics" || e.Interval != "10s" || !e.HonorLabels {
		t.Errorf("endpoint %+v, want port metrics, path /metrics, interval 10s, honorLabels", e)
	}

	scraped := 0
	for _, d := range ofKind[deployment](t, out, "Deployment") {
		pod := d.Spec.Template
		selected := slices.Contains(namespaces, d.Metadata.Namespace)
		for k, v := range m.Spec.Selector.MatchLabels {
			selected = selected && pod.Metadata.Labels[k] == v
		}
		port := 0
		for _, c := range pod.Spec.Containers {
			for _, p := range c.Ports {
				if p.Name == e.Port {
					port = p.ContainerPort
				}
			}
		}
		annotated := pod.Metadata.Annotations["prometheus.io/port"] == "9102"
		if got := selected && port == 9102; got != annotated {
			t.Errorf("Deployment %s/%s: scraped by PodMonitor %t, by annotation %t", d.Metadata.Namespace, d.Metadata.Name, got, annotated)
		}
		if annotated {
			scraped++
		}
	}
	if scraped == 0 {
		t.Fatal("no annotated Deployment rendered; the check would pass vacuously")
	}
	// Istio's waypoint pod inherits part-of and names its port 15020 metrics.
	if x := m.Spec.Selector.MatchExpressions; len(x) != 1 || x[0].Key != "gateway.networking.k8s.io/gateway-name" || x[0].Operator != "DoesNotExist" {
		t.Errorf("selector expressions %+v, want gateway pods left out", x)
	}
}

// TestCloudPrometheus renders with an outside stack's Prometheus. The default
// podLabels must also match a kube-prometheus-stack pod, or the external
// namespace's NetworkPolicy blocks its scrapes.
func TestCloudPrometheus(t *testing.T) {
	out := render(t,
		"--set", "mesh.trustDomain=east.local",
		"--set", "prometheus.namespace=telemetry",
		"--set", "prometheus.serviceAccount=kube-prometheus-stack-prometheus")
	const principal = "east.local/ns/telemetry/sa/kube-prometheus-stack-prometheus"
	if !bytes.Contains(out, []byte(principal)) {
		t.Errorf("no policy admits %s", principal)
	}
	var policy struct {
		Spec struct {
			Ingress []struct {
				From []struct {
					NamespaceSelector labelSelector `json:"namespaceSelector"`
					PodSelector       labelSelector `json:"podSelector"`
				} `json:"from"`
				Ports []struct {
					Port int `json:"port"`
				} `json:"ports"`
			} `json:"ingress"`
		} `json:"spec"`
	}
	policies := ofKind[json.RawMessage](t, out, "NetworkPolicy")
	if len(policies) != 1 {
		t.Fatalf("%d NetworkPolicies rendered, want 1", len(policies))
	}
	if err := json.Unmarshal(policies[0], &policy); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, in := range policy.Spec.Ingress {
		if len(in.Ports) != 1 || in.Ports[0].Port != 9102 {
			continue
		}
		found = true
		from := in.From[0]
		if ns := from.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]; ns != "telemetry" {
			t.Errorf("scrape allowed from namespace %q, want telemetry", ns)
		}
		if want := map[string]string{"app.kubernetes.io/name": "prometheus"}; !maps.Equal(from.PodSelector.MatchLabels, want) {
			t.Errorf("scrape allowed from pods %v, want %v", from.PodSelector.MatchLabels, want)
		}
	}
	if !found {
		t.Error("NetworkPolicy allows no scrape on 9102")
	}
}

type labelSelector struct {
	MatchLabels map[string]string `json:"matchLabels"`
}

// TestOutsideStackSettingsRequired fails the render, not the running demo,
// when a setting that points at the outside stack is empty.
func TestOutsideStackSettingsRequired(t *testing.T) {
	for _, key := range []string{"prometheus.url", "tracing.backend.name"} {
		_, err := helmTemplate(t, "--set", key+"=")
		if err == nil || !strings.Contains(err.Error(), key+" is required") {
			t.Errorf("empty %s: err %v, want %q", key, err, key+" is required")
		}
	}
}

// TestDataImageTagsRequired fails the render, not the image pull, when a data
// image has no tag, as in a chart installed straight from a checkout.
func TestDataImageTagsRequired(t *testing.T) {
	for _, key := range []string{"osrm.image.tag", "placesData.image.tag"} {
		_, err := helmTemplate(t, "--set", key+"=")
		if err == nil || !strings.Contains(err.Error(), key+" is required") {
			t.Errorf("empty %s: err %v, want %q", key, err, key+" is required")
		}
	}
}

// TestTilesIsNotRestartedWhileCold checks that no probe restarts the tiles
// pod for a cache it cannot fill, as when it starts offline.
func TestTilesIsNotRestartedWhileCold(t *testing.T) {
	type probe struct {
		HTTPGet struct {
			Path string `json:"path"`
		} `json:"httpGet"`
	}
	type tilesDeployment struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Readiness probe  `json:"readinessProbe"`
						Liveness  probe  `json:"livenessProbe"`
						Startup   *probe `json:"startupProbe"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	for _, d := range ofKind[tilesDeployment](t, render(t), "Deployment") {
		if d.Metadata.Name != "tiles" {
			continue
		}
		c := d.Spec.Template.Spec.Containers[0]
		if c.Readiness.HTTPGet.Path != "/readyz" || c.Liveness.HTTPGet.Path != "/healthz" || c.Startup != nil {
			t.Errorf("probes: readiness %q, liveness %q, startup set %t; want /readyz, /healthz and none",
				c.Readiness.HTTPGet.Path, c.Liveness.HTTPGet.Path, c.Startup != nil)
		}
		return
	}
	t.Fatal("no tiles Deployment rendered")
}

// TestHistoryPasswordStaysOutOfPostgresLog checks that the session that sets
// the history password first turns off logging of statement text, which
// Postgres otherwise does when the statement fails.
func TestHistoryPasswordStaysOutOfPostgresLog(t *testing.T) {
	for _, job := range ofKind[hookJob](t, render(t), "Job") {
		if !strings.HasPrefix(job.Metadata.Name, "history-db-init-") {
			continue
		}
		script := strings.Join(job.Spec.Template.Spec.Containers[0].Command, "\n")
		before, _, found := strings.Cut(script, "ALTER ROLE history")
		if !found {
			t.Fatal("the Job sets no history password")
		}
		for _, setting := range []string{"SET log_min_error_statement = panic;", "SET log_statement = none;"} {
			if !strings.Contains(before, setting) {
				t.Errorf("no %q before the password is set", setting)
			}
		}
		return
	}
	t.Fatal("no history-db-init Job rendered")
}

// TestImagesMatchVersions checks that the chart's own image defaults, which
// installs other than hack/up.sh use, are the pins in versions.env.
func TestImagesMatchVersions(t *testing.T) {
	out, err := exec.Command("bash", "-c",
		`source ../platform/versions.env && printf '%s\n' "$NATS_IMAGE" "$POSTGRES_IMAGE" "$KEYCLOAK_IMAGE" "$YQ_IMAGE"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	manifests := render(t)
	for _, image := range strings.Fields(string(out)) {
		if !strings.Contains(image, "@sha256:") {
			t.Errorf("%s is not pinned by digest", image)
		}
		if !bytes.Contains(manifests, []byte("image: "+image+"\n")) {
			t.Errorf("no container runs %s", image)
		}
		tag, _, _ := strings.Cut(image, "@")
		if bytes.Contains(manifests, []byte("image: "+tag+"\n")) {
			t.Errorf("a container runs %s without its digest", tag)
		}
	}
}

type resourceRequests struct {
	Requests struct {
		CPU    string `json:"cpu"`
		Memory string `json:"memory"`
	} `json:"requests"`
}

// TestWorkloadsRequestResources checks every container that carries the demo
// reserves CPU and memory, so a busy shared cluster cannot starve it. The two
// NATS helpers use next to nothing.
func TestWorkloadsRequestResources(t *testing.T) {
	idle := []string{"reloader", "nats-box"}
	check := func(name string, r resourceRequests) {
		if r.Requests.CPU == "" || r.Requests.Memory == "" {
			t.Errorf("%s requests cpu %q and memory %q, want both", name, r.Requests.CPU, r.Requests.Memory)
		}
	}
	type workload struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name      string           `json:"name"`
						Resources resourceRequests `json:"resources"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	manifests := render(t)
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		for _, w := range ofKind[workload](t, manifests, kind) {
			for _, c := range w.Spec.Template.Spec.Containers {
				if !slices.Contains(idle, c.Name) {
					check(w.Metadata.Name+"/"+c.Name, c.Resources)
				}
			}
		}
	}

	type gatewayParameters struct {
		Spec struct {
			Kube struct {
				EnvoyContainer struct {
					Resources resourceRequests `json:"resources"`
				} `json:"envoyContainer"`
			} `json:"kube"`
		} `json:"spec"`
	}
	params := ofKind[gatewayParameters](t, manifests, "GatewayParameters")
	if len(params) == 0 {
		t.Fatal("no GatewayParameters")
	}
	for _, p := range params {
		check("ingress", p.Spec.Kube.EnvoyContainer.Resources)
	}
}

// TestDiskPodsHavePriority checks every pod with a disk of its own names the
// chart's PriorityClass. A cloud disk lives in one zone, so on a full node
// such a pod must be able to replace one that can run elsewhere.
func TestDiskPodsHavePriority(t *testing.T) {
	type workload struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			VolumeClaimTemplates []struct{} `json:"volumeClaimTemplates"`
			Template             struct {
				Spec struct {
					PriorityClassName string `json:"priorityClassName"`
					Volumes           []struct {
						PersistentVolumeClaim *struct{} `json:"persistentVolumeClaim"`
					} `json:"volumes"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	type priorityClass struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Value         int  `json:"value"`
		GlobalDefault bool `json:"globalDefault"`
	}
	manifests := render(t)
	classes := ofKind[priorityClass](t, manifests, "PriorityClass")
	if len(classes) != 1 {
		t.Fatalf("%d PriorityClasses, want 1", len(classes))
	}
	class := classes[0]
	if class.Value <= 0 || class.GlobalDefault {
		t.Errorf("PriorityClass value %d, globalDefault %t: want it above other pods", class.Value, class.GlobalDefault)
	}

	var pinned []string
	for _, kind := range []string{"Deployment", "StatefulSet"} {
		for _, w := range ofKind[workload](t, manifests, kind) {
			pod := w.Spec.Template.Spec
			hasDisk := len(w.Spec.VolumeClaimTemplates) > 0
			for _, v := range pod.Volumes {
				hasDisk = hasDisk || v.PersistentVolumeClaim != nil
			}
			want := ""
			if hasDisk {
				want = class.Metadata.Name
				pinned = append(pinned, w.Metadata.Name)
			}
			if pod.PriorityClassName != want {
				t.Errorf("%s has priorityClassName %q, want %q", w.Metadata.Name, pod.PriorityClassName, want)
			}
		}
	}
	slices.Sort(pinned)
	if want := []string{"nats", "postgres", "tiles"}; !slices.Equal(pinned, want) {
		t.Errorf("workloads with a disk: %v, want %v", pinned, want)
	}
}
