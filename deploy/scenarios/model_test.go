package scenarios_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/deploy/scenarios"
)

func loadCase(t *testing.T, name string) ([]scenarios.Scenario, error) {
	t.Helper()
	return scenarios.Load(os.DirFS("testdata/" + name))
}

func wantLoadError(t *testing.T, name, contains string) {
	t.Helper()
	_, err := loadCase(t, name)
	if err == nil {
		t.Fatalf("Load(%s): want error containing %q, got nil", name, contains)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("Load(%s): error %q does not contain %q", name, err, contains)
	}
}

func TestLoadValid(t *testing.T) {
	list, err := loadCase(t, "valid")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(list) != 2 || list[0].Name != "canary" || list[1].Name != "identity" {
		t.Fatalf("Load: got %+v, want canary and identity in order", list)
	}
	canary := list[0]
	if canary.Title != "Canary" || canary.Evidence != "quotes" || len(canary.Steps) != 2 {
		t.Fatalf("canary: got %+v", canary)
	}
	if got := canary.Steps[1].Probes; len(got) != 2 || got[0] != "history-forge" {
		t.Fatalf("canary step 2 probes: got %v", got)
	}
	if got := canary.Steps[0].Verify; len(got) != 1 || got[0] != "exfil" {
		t.Fatalf("canary step 1 verify: got %v", got)
	}
}

func TestLoadRejectsUnknownVerifyProbe(t *testing.T) {
	wantLoadError(t, "unknown-verify-probe", `unknown probe "port-scan"`)
}

func TestLoadRejectsAsymmetricExclusion(t *testing.T) {
	wantLoadError(t, "asymmetric-exclusion", "identity does not exclude canary")
}

func TestLoadRejectsUnprefixedName(t *testing.T) {
	wantLoadError(t, "unprefixed-name", `"canary-route" must start with "scn-canary-"`)
}

func TestLoadRejectsMissingLabel(t *testing.T) {
	wantLoadError(t, "missing-label", "label hail.demo/scenario=canary")
}

func TestLoadRejectsFloodAction(t *testing.T) {
	wantLoadError(t, "flood-action", `unknown action "flood-on"`)
}

func TestLoadRequiresSummary(t *testing.T) {
	wantLoadError(t, "missing-summary", "summary")
}

func TestRenderSubstitutesVars(t *testing.T) {
	list, err := loadCase(t, "valid")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	v := scenarios.Vars{AppNamespace: "app-ns", InfraNamespace: "infra-ns", TrustDomain: "east.local", PrometheusPrincipal: "east.local/ns/obs/sa/prom"}
	objs, err := list[0].Render(1, v)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("Render: got %d objects, want 2", len(objs))
	}
	// No namespace in the manifest means the app namespace.
	if got := objs[0].GetNamespace(); got != "app-ns" {
		t.Fatalf("route namespace: got %q, want app-ns", got)
	}
	if got := objs[1].GetNamespace(); got != "infra-ns" {
		t.Fatalf("policy namespace: got %q, want infra-ns", got)
	}
	text, err := list[0].Manifests(1, v)
	if err != nil {
		t.Fatalf("Manifests: %v", err)
	}
	for _, want := range []string{"east.local/ns/app-ns/sa/ingress", "east.local/ns/obs/sa/prom"} {
		if !strings.Contains(text, want) {
			t.Fatalf("Manifests: principal %s not substituted:\n%s", want, text)
		}
	}
	if _, err := list[0].Render(3, v); err == nil {
		t.Fatal("Render(3): want out-of-range error")
	}
}

func TestEmbeddedScenariosLoad(t *testing.T) {
	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		t.Fatalf("Load(FS): %v", err)
	}
	var names []string
	for _, s := range list {
		names = append(names, s.Name)
	}
	want := "dispatch-mirror,egress-control,fault-injection,identity-routing,pricing-canary,replay,resilience,zero-trust"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("Load(FS): got %s, want %s", got, want)
	}
}

// TestManifestsUseTrustDomain fails if a real scenario manifest hardcodes
// an identity's trust domain.
func TestManifestsUseTrustDomain(t *testing.T) {
	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		t.Fatalf("Load(FS): %v", err)
	}
	v := scenarios.Vars{
		AppNamespace:        "app",
		InfraNamespace:      "infra",
		EgressNamespace:     "egress",
		ExternalNamespace:   "external",
		TrustDomain:         "east.local",
		PrometheusPrincipal: "east.local/ns/observability/sa/prometheus",
	}
	for _, s := range list {
		for step := range s.Steps {
			// Every manifest is applied by some step, so this covers all files.
			text, err := s.Manifests(step+1, v)
			if err != nil {
				t.Fatalf("%s step %d: %v", s.Name, step+1, err)
			}
			if strings.Contains(text, "cluster.local/ns/") {
				t.Errorf("%s step %d applies a cluster.local principal", s.Name, step+1)
			}
		}
	}
}

// TestEmbeddedScenariosOnOneServiceExcludeEachOther checks that scenarios
// routing the same Service exclude each other: a VirtualService is ignored
// while an HTTPRoute is attached to its host, and two VirtualServices on
// one host do not merge predictably.
func TestEmbeddedScenariosOnOneServiceExcludeEachOther(t *testing.T) {
	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		t.Fatalf("Load(FS): %v", err)
	}
	v := scenarios.Vars{AppNamespace: "app", InfraNamespace: "infra", EgressNamespace: "egress", ExternalNamespace: "external"}
	services := map[string]map[string]bool{} // scenario -> routed Services
	for _, s := range list {
		services[s.Name] = map[string]bool{}
		for step := range s.Steps {
			objs, err := s.Render(step+1, v)
			if err != nil {
				t.Fatalf("%s step %d: %v", s.Name, step+1, err)
			}
			for _, o := range objs {
				switch o.GetKind() {
				case "VirtualService":
					hosts, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "hosts")
					for _, h := range hosts {
						services[s.Name][strings.SplitN(h, ".", 2)[0]] = true
					}
				case "HTTPRoute":
					refs, _, _ := unstructured.NestedSlice(o.Object, "spec", "parentRefs")
					for _, r := range refs {
						if m, ok := r.(map[string]any); ok && m["kind"] == "Service" {
							services[s.Name][m["name"].(string)] = true
						}
					}
				}
			}
		}
	}
	for _, a := range list {
		for _, b := range list {
			if a.Name >= b.Name {
				continue
			}
			for svc := range services[a.Name] {
				if services[b.Name][svc] && !slices.Contains(a.Excludes, b.Name) {
					t.Errorf("%s and %s both route Service %s but do not exclude each other", a.Name, b.Name, svc)
				}
			}
		}
	}
	if !services["resilience"]["matching"] || !services["fault-injection"]["matching"] {
		t.Fatalf("resilience and fault-injection should both route matching: %v", services)
	}
}

// TestOutlierDetectionIgnoresZones checks that a policy that ejects pods
// turns locality routing off. Istio turns it on with outlier detection, so
// the waypoint would only call pods in its own zone and never eject a broken
// one in another.
func TestOutlierDetectionIgnoresZones(t *testing.T) {
	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		t.Fatalf("Load(FS): %v", err)
	}
	v := scenarios.Vars{AppNamespace: "app", InfraNamespace: "infra", EgressNamespace: "egress", ExternalNamespace: "external"}
	checked := 0
	for _, s := range list {
		for step := range s.Steps {
			objs, err := s.Render(step+1, v)
			if err != nil {
				t.Fatalf("%s step %d: %v", s.Name, step+1, err)
			}
			for _, o := range objs {
				policy, _, _ := unstructured.NestedMap(o.Object, "spec", "trafficPolicy")
				if policy["outlierDetection"] == nil {
					continue
				}
				checked++
				enabled, found, err := unstructured.NestedBool(policy, "loadBalancer", "localityLbSetting", "enabled")
				if err != nil || !found || enabled {
					t.Errorf("%s step %d: %s must set localityLbSetting.enabled to false", s.Name, step+1, o.GetName())
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no scenario uses outlier detection")
	}
}
