package hack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sandboxFakes stand in for every tool images.sh and up.sh run. The kind
// cluster exists and holds images; the mesh install stops at istioctl.
var sandboxFakes = map[string]string{
	"kind": `case "$1 $2" in "get clusters") echo hail ;; esac`,
	"podman": `echo "podman $*" >>"$FAKE_LOG"
case "$1" in
  inspect) echo "$FAKE_NODE_IMAGE" ;;
  port) echo "0.0.0.0:8081 0.0.0.0:8082" ;;
  exec) echo "kind.local/hail-trip-service" ;;
  save) : >"$3" ;;
esac`,
	"make":     `echo "make $*" >>"$FAKE_LOG"`,
	"istioctl": `echo "istioctl $*" >>"$FAKE_LOG"; exit 9`,
	"kubectl":  `echo "kubectl $*" >>"$FAKE_LOG"`,
	"helm":     `echo "helm $*" >>"$FAKE_LOG"`,
	"curl":     `echo "curl $*" >>"$FAKE_LOG"; exit 9`,
}

// sandbox is a throwaway git checkout with the real hack scripts and a few
// source files.
type sandbox struct {
	dir string
	env []string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	s := &sandbox{dir: t.TempDir()}
	for _, f := range []string{"hack/lib.sh", "hack/images.sh", "hack/up.sh", "hack/platform.sh", "deploy/platform/versions.env"} {
		data, err := os.ReadFile(filepath.Join("..", f))
		if err != nil {
			t.Fatal(err)
		}
		s.write(t, f, string(data))
	}
	for f, content := range map[string]string{
		".gitignore":                    "bin/\nfakes/\nlog\nservices/web/dist/*\n",
		"go.mod":                        "module x\n",
		"go.sum":                        "",
		"pkg/a/a.go":                    "package a\n",
		"pkg/a/a_test.go":               "package a\n",
		"services/tiles/main.go":        "package main\n",
		"services/tiles/testdata/x.txt": "x\n",
		"deploy/scenarios/s/route.yaml": "a: 1\n",
		"deploy/chart/values.yaml":      "a: 1\n",
		"images/osrm/Dockerfile":        "FROM x\n",
		"web/src/main.tsx":              "main\n",
		"web/src/main.test.tsx":         "test\n",
		"web/src/routeTree.gen.ts":      "routes\n",
		"web/e2e/x.spec.ts":             "spec\n",
		"docs/a.md":                     "doc\n",
		"services/tiles/README.md":      "doc\n",
	} {
		s.write(t, f, content)
	}
	for tool, script := range sandboxFakes {
		s.write(t, "fakes/"+tool, "#!/usr/bin/env bash\n"+script+"\n")
	}
	pin := func(name string) string {
		out, err := exec.Command("bash", "-c", "source ../deploy/platform/versions.env && echo $"+name).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	s.write(t, "bin/ko", "#!/usr/bin/env bash\n[[ $1 == version ]] && echo "+strings.TrimPrefix(pin("KO_VERSION"), "v")+"\nexit 0\n")
	s.write(t, "bin/istioctl", "#!/usr/bin/env bash\n[[ $1 == version ]] && echo "+pin("ISTIO_VERSION")+" && exit 0\n"+sandboxFakes["istioctl"]+"\n")
	s.env = append(cleanEnv(),
		"PATH="+filepath.Join(s.dir, "fakes")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KUBECONFIG=/dev/null",
		"KIND_EXPERIMENTAL_PROVIDER=podman",
		"FAKE_NODE_IMAGE="+pin("KIND_NODE_IMAGE"),
		"FAKE_LOG="+filepath.Join(s.dir, "log"),
	)
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"},
	} {
		if out, err := s.run(t, "git", args...); err != nil {
			t.Fatalf("git %v: %v:\n%s", args, err, out)
		}
	}
	return s
}

func (s *sandbox) write(t *testing.T, name, content string) {
	t.Helper()
	p := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (s *sandbox) run(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = s.dir
	cmd.Env = s.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// log returns the calls the fakes recorded since the last call to log.
func (s *sandbox) log(t *testing.T) string {
	t.Helper()
	p := filepath.Join(s.dir, "log")
	data, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// makeImages runs hack/images.sh.
func (s *sandbox) makeImages(t *testing.T) {
	t.Helper()
	if out, err := s.run(t, "hack/images.sh"); err != nil {
		t.Fatalf("images.sh: %v:\n%s", err, out)
	}
}

// TestDataImagesAreRebuilt checks that make images builds the data images
// even when an older build of them exists, so a changed recipe is not missed.
func TestDataImagesAreRebuilt(t *testing.T) {
	s := newSandbox(t)
	s.makeImages(t)
	log := s.log(t)
	for _, target := range []string{"image-osrm", "image-places-data"} {
		if !strings.Contains(log, " "+target+" ") {
			t.Errorf("make %s did not run:\n%s", target, log)
		}
	}
}
