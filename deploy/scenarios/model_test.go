package scenarios_test

import (
	"os"
	"strings"
	"testing"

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

func TestRenderSubstitutesNamespaces(t *testing.T) {
	list, err := loadCase(t, "valid")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	v := scenarios.Vars{AppNamespace: "app-ns", InfraNamespace: "infra-ns"}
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
	if !strings.Contains(text, "cluster.local/ns/app-ns/sa/ingress") {
		t.Fatalf("Manifests: principal not substituted:\n%s", text)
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
	if !strings.Contains(strings.Join(names, ","), "replay") {
		t.Fatalf("Load(FS): got %v, want replay among them", names)
	}
}
