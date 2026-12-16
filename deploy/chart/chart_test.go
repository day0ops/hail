// Package chart_test renders the Helm chart and checks invariants of its
// output. It needs helm on PATH, like make up.
package chart_test

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"slices"
	"testing"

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
	Kind     string `json:"kind"`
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

// render runs helm template on the chart. The output holds generated
// secrets, so it is never logged.
func render(t *testing.T) []byte {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm is required on PATH to render the chart")
	}
	var out, stderr bytes.Buffer
	cmd := exec.Command("helm", "template", "hail", ".", "--namespace", "rideshare")
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.String())
	}
	return out.Bytes()
}

func routes(t *testing.T, manifests []byte) []httpRoute {
	t.Helper()
	var out []httpRoute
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
		var r httpRoute
		if err := yaml.Unmarshal(doc, &r); err != nil {
			t.Fatalf("decode manifest: %v", err)
		}
		if r.Kind == "HTTPRoute" {
			out = append(out, r)
		}
		doc = doc[:0]
	}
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
