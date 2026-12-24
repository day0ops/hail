// Package chart_test renders the Helm chart and checks invariants of its
// output. It needs helm on PATH, like make up.
package chart_test

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"slices"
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
}

type httpRoute struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Rules []struct {
			Matches []struct {
				Path struct {
					Value string `json:"value"`
				} `json:"path"`
			} `json:"matches"`
			Filters []filter `json:"filters"`
		} `json:"rules"`
	} `json:"spec"`
}

// render runs helm template on the chart with any extra flags in args. The
// output holds generated secrets, so it is never logged.
func render(t *testing.T, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm is required on PATH to render the chart")
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", append([]string{"template", "hail", ".", "--namespace", "rideshare"}, args...)...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.String())
	}
	return out.Bytes()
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
