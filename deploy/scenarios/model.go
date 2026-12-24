package scenarios

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// LabelScenario labels every resource a scenario creates with the
// scenario's name, so state can be read back and reverted by label.
const LabelScenario = "hail.demo/scenario"

// specFile is the file in each scenario folder that defines the scenario.
const specFile = "scenario.yaml"

// ProbeAction is the action that runs probes: a step's probes, and its
// verify probes.
const ProbeAction = "rogue-probe"

// actions holds the actions a step may name. flood-on and flood-off (spec
// 7.1) belong to the enterprise rate limiting scenario and are rejected.
var actions = []string{ProbeAction, "chaos-on", "chaos-off", "kill-query-service"}

// probes holds the probes a rogue-probe step may list.
var probes = []string{"history-forge", "trip-complete", "nats-dump", "exfil"}

var nameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// Scenario is one demo scenario: ordered steps applied one at a time, and
// the scenarios it cannot run alongside because they configure the same
// Service.
type Scenario struct {
	// Name is the scenario's folder name.
	Name     string
	Title    string
	Summary  string
	Evidence string
	Excludes []string
	Steps    []Step

	// files maps a manifest file name to its template text.
	files map[string]string
}

// Step is one scenario step: manifest files to apply or delete, and an
// optional action ops-api runs after them.
type Step struct {
	Label  string   `json:"label"`
	Apply  []string `json:"apply,omitempty"`
	Delete []string `json:"delete,omitempty"`
	Action string   `json:"action,omitempty"`
	// Probes lists the probes a rogue-probe action runs, in order.
	Probes []string `json:"probes,omitempty"`
	// Verify lists probes the mesh must deny before the step counts as
	// applied, so a policy step is in effect when it reports done.
	Verify []string `json:"verify,omitempty"`
}

// Vars are the namespaces and identities manifests reference as template
// fields, e.g. {{ .AppNamespace }}.
type Vars struct {
	AppNamespace, InfraNamespace, EgressNamespace, ExternalNamespace string
	// TrustDomain is the mesh's trust domain, the first segment of every
	// principal a manifest names.
	TrustDomain string
	// PrometheusPrincipal is the SPIFFE principal of the Prometheus server
	// that scrapes the services' metrics port.
	PrometheusPrincipal string
}

// spec is the scenario.yaml document.
type spec struct {
	Title    string   `json:"title"`
	Summary  string   `json:"summary"`
	Evidence string   `json:"evidence"`
	Excludes []string `json:"excludes,omitempty"`
	Steps    []Step   `json:"steps"`
}

// validationVars renders manifests during Load, where only names and labels
// are checked.
var validationVars = Vars{
	AppNamespace:        "app",
	InfraNamespace:      "infra",
	EgressNamespace:     "egress",
	ExternalNamespace:   "external",
	TrustDomain:         "cluster.local",
	PrometheusPrincipal: "cluster.local/ns/observability/sa/prometheus",
}

// Load reads every top-level folder of fsys as a scenario, in name order,
// and validates the set: known actions and probes, existing manifest files,
// manifests named scn-<name>-... and labeled hail.demo/scenario=<name>, and
// exclusions that name known scenarios and are declared on both sides.
func Load(fsys fs.FS) ([]Scenario, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("scenarios: read root: %w", err)
	}
	var list []Scenario
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		s, err := loadOne(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("scenarios: %s: %w", e.Name(), err)
		}
		list = append(list, s)
	}
	if err := checkExclusions(list); err != nil {
		return nil, fmt.Errorf("scenarios: %w", err)
	}
	return list, nil
}

func loadOne(fsys fs.FS, name string) (Scenario, error) {
	if !nameRE.MatchString(name) {
		return Scenario{}, errors.New("folder name must be a lowercase DNS label")
	}
	raw, err := fs.ReadFile(fsys, path.Join(name, specFile))
	if err != nil {
		return Scenario{}, err
	}
	var sp spec
	if err := yaml.UnmarshalStrict(raw, &sp); err != nil {
		return Scenario{}, fmt.Errorf("parse %s: %w", specFile, err)
	}
	s := Scenario{
		Name:     name,
		Title:    sp.Title,
		Summary:  sp.Summary,
		Evidence: sp.Evidence,
		Excludes: sp.Excludes,
		Steps:    sp.Steps,
		files:    map[string]string{},
	}
	if s.Title == "" || s.Summary == "" || s.Evidence == "" {
		return Scenario{}, errors.New("title, summary and evidence are required")
	}
	if len(s.Steps) == 0 {
		return Scenario{}, errors.New("at least one step is required")
	}
	for i, st := range s.Steps {
		if err := s.checkStep(fsys, st); err != nil {
			return Scenario{}, fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	for i := range s.Steps {
		if _, err := s.renderStep(i+1, validationVars); err != nil {
			return Scenario{}, err
		}
	}
	return s, nil
}

// checkStep validates st and reads the manifest files it names into s.files.
func (s *Scenario) checkStep(fsys fs.FS, st Step) error {
	if st.Label == "" {
		return errors.New("label is required")
	}
	if len(st.Apply) == 0 && len(st.Delete) == 0 && st.Action == "" {
		return errors.New("a step must apply, delete or run an action")
	}
	if st.Action != "" && !slices.Contains(actions, st.Action) {
		return fmt.Errorf("unknown action %q", st.Action)
	}
	if st.Action == ProbeAction && len(st.Probes) == 0 {
		return errors.New("rogue-probe needs probes")
	}
	if st.Action != ProbeAction && len(st.Probes) > 0 {
		return errors.New("probes are only valid with rogue-probe")
	}
	for _, p := range slices.Concat(st.Probes, st.Verify) {
		if !slices.Contains(probes, p) {
			return fmt.Errorf("unknown probe %q", p)
		}
	}
	for _, f := range slices.Concat(st.Apply, st.Delete) {
		if _, ok := s.files[f]; ok {
			continue
		}
		if f == specFile || path.Base(f) != f {
			return fmt.Errorf("invalid manifest file %q", f)
		}
		b, err := fs.ReadFile(fsys, path.Join(s.Name, f))
		if err != nil {
			return err
		}
		s.files[f] = string(b)
	}
	return nil
}

func checkExclusions(list []Scenario) error {
	byName := map[string]Scenario{}
	for _, s := range list {
		byName[s.Name] = s
	}
	for _, s := range list {
		for _, x := range s.Excludes {
			other, ok := byName[x]
			switch {
			case x == s.Name:
				return fmt.Errorf("%s excludes itself", s.Name)
			case !ok:
				return fmt.Errorf("%s excludes unknown scenario %s", s.Name, x)
			case !slices.Contains(other.Excludes, s.Name):
				return fmt.Errorf("%s excludes %s but %s does not exclude %s", s.Name, x, x, s.Name)
			}
		}
	}
	return nil
}

// MarkerName is the ConfigMap ops-api writes to record a scenario's
// current step. Manifests may not use it.
func MarkerName(scenario string) string {
	return "scn-" + scenario + "-step"
}

// Render returns the objects step (1-based) applies, with v substituted. An
// object without a namespace gets v.AppNamespace.
func (s Scenario) Render(step int, v Vars) ([]*unstructured.Unstructured, error) {
	r, err := s.renderStep(step, v)
	return r.apply, err
}

// RenderDelete returns the objects step (1-based) deletes, with v
// substituted.
func (s Scenario) RenderDelete(step int, v Vars) ([]*unstructured.Unstructured, error) {
	r, err := s.renderStep(step, v)
	return r.delete, err
}

// Manifests returns the rendered YAML text of the files step (1-based)
// applies, for display.
func (s Scenario) Manifests(step int, v Vars) (string, error) {
	r, err := s.renderStep(step, v)
	return r.text, err
}

type rendered struct {
	text          string
	apply, delete []*unstructured.Unstructured
}

func (s Scenario) renderStep(step int, v Vars) (rendered, error) {
	if step < 1 || step > len(s.Steps) {
		return rendered{}, fmt.Errorf("step %d out of range 1-%d", step, len(s.Steps))
	}
	st := s.Steps[step-1]
	var r rendered
	var texts []string
	for _, f := range st.Apply {
		text, objs, err := s.renderFile(f, v)
		if err != nil {
			return rendered{}, err
		}
		texts = append(texts, strings.TrimSpace(text))
		r.apply = append(r.apply, objs...)
	}
	for _, f := range st.Delete {
		_, objs, err := s.renderFile(f, v)
		if err != nil {
			return rendered{}, err
		}
		r.delete = append(r.delete, objs...)
	}
	r.text = strings.Join(texts, "\n---\n")
	return r, nil
}

func (s Scenario) renderFile(file string, v Vars) (string, []*unstructured.Unstructured, error) {
	tmpl, err := template.New(file).Option("missingkey=error").Parse(s.files[file])
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", file, err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, v); err != nil {
		return "", nil, fmt.Errorf("%s: %w", file, err)
	}
	text := buf.String()
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(text), 4096)
	var objs []*unstructured.Unstructured
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", nil, fmt.Errorf("%s: %w", file, err)
		}
		if len(doc) == 0 {
			continue
		}
		obj := &unstructured.Unstructured{Object: doc}
		if err := s.checkObject(obj); err != nil {
			return "", nil, fmt.Errorf("%s: %w", file, err)
		}
		if obj.GetNamespace() == "" {
			obj.SetNamespace(v.AppNamespace)
		}
		objs = append(objs, obj)
	}
	return text, objs, nil
}

func (s Scenario) checkObject(obj *unstructured.Unstructured) error {
	name := obj.GetName()
	if obj.GetAPIVersion() == "" || obj.GetKind() == "" {
		return fmt.Errorf("object %q needs apiVersion and kind", name)
	}
	if prefix := "scn-" + s.Name + "-"; !strings.HasPrefix(name, prefix) {
		return fmt.Errorf("object name %q must start with %q", name, prefix)
	}
	if name == MarkerName(s.Name) {
		return fmt.Errorf("object name %q is reserved for the step marker", name)
	}
	if obj.GetLabels()[LabelScenario] != s.Name {
		return fmt.Errorf("object %q needs label %s=%s", name, LabelScenario, s.Name)
	}
	return nil
}
