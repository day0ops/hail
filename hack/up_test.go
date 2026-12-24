package hack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sandboxFakes stand in for every tool images.sh and up.sh run. The kind
// cluster exists and holds images. There is no network until a test adds one.
var sandboxFakes = map[string]string{
	"kind": `case "$1 $2" in "get clusters") echo hail ;; esac`,
	"podman": `echo "podman $*" >>"$FAKE_LOG"
case "$1" in
  inspect) echo "$FAKE_NODE_IMAGE" ;;
  port) echo "0.0.0.0:8081 0.0.0.0:8082" ;;
  exec) echo "kind.local/hail-trip-service" ;;
  save) : >"$3" ;;
esac`,
	"make": `echo "make $*" >>"$FAKE_LOG"`,
	"kubectl": `echo "kubectl $*" >>"$FAKE_LOG"
case " $* " in *" get gatewayclass "*) printf True ;; esac`,
	// The downloads work while the file "online" exists. "partial" cuts them
	// short.
	"curl": `echo "curl $*" >>"$FAKE_LOG"
[[ -f "$SANDBOX/partial" ]] && echo par >"$3" && exit 18
[[ -f "$SANDBOX/online" ]] || exit 6
echo "$4" >"$3"`,
	"helm": `echo "helm $*" >>"$FAKE_LOG"
case "$1" in
  pull) [[ -f "$SANDBOX/online" ]] || exit 1; echo "$2 $4" >"$(basename "$2")-$4.tgz" ;;
  upgrade) [[ -f "$4" ]] || { echo "no chart file $4"; exit 1; } ;;
  *) exit 1 ;;
esac`,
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
	for _, f := range []string{"hack/lib.sh", "hack/images.sh", "hack/up.sh", "hack/platform.sh", "hack/data-tag.sh", "deploy/platform/versions.env"} {
		data, err := os.ReadFile(filepath.Join("..", f))
		if err != nil {
			t.Fatal(err)
		}
		s.write(t, f, string(data))
	}
	for f, content := range map[string]string{
		".gitignore":                    "bin/\nfakes/\nlog\nonline\npartial\nservices/web/dist/*\n",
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
		"deploy/platform/checksums.txt": "",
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
	s.write(t, "bin/istioctl", "#!/usr/bin/env bash\n[[ $1 == version ]] && echo "+pin("ISTIO_VERSION")+"\nexit 0\n")
	s.env = append(cleanEnv(),
		"PATH="+filepath.Join(s.dir, "fakes")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KUBECONFIG=/dev/null",
		"KIND_EXPERIMENTAL_PROVIDER=podman",
		"FAKE_NODE_IMAGE="+pin("KIND_NODE_IMAGE"),
		"SANDBOX="+s.dir,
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

// TestUpStopsOnStaleImages checks that up.sh stops before the install when a
// file that goes into an image changed since make images, and only then.
func TestUpStopsOnStaleImages(t *testing.T) {
	const message = "Images are older than the source. Run 'make images' first."
	s := newSandbox(t)
	// stale runs up.sh, which in the sandbox stops at the first download.
	stale := func() bool {
		t.Helper()
		out, err := s.run(t, "hack/up.sh")
		if err == nil {
			t.Fatalf("up.sh succeeded in the sandbox:\n%s", out)
		}
		installed := strings.Contains(s.log(t), "curl ")
		if got := strings.Contains(out, message); got == installed {
			t.Fatalf("stale message %t, install started %t:\n%s", got, installed, out)
		}
		return !installed
	}

	if !stale() {
		t.Error("images without recorded sources were accepted")
	}
	// Uncommitted work is part of the build.
	s.write(t, "pkg/a/a.go", "package a // edited\n")
	s.write(t, "services/new/main.go", "package main\n")
	s.makeImages(t)
	if stale() {
		t.Fatal("stale right after make images")
	}

	for _, f := range []string{
		"pkg/a/a_test.go", "services/tiles/testdata/x.txt", "deploy/chart/values.yaml", "web/src/main.test.tsx",
		"web/src/routeTree.gen.ts", "web/e2e/x.spec.ts", "docs/a.md", "services/tiles/README.md", "services/web/dist/index.html",
	} {
		s.write(t, f, "changed\n")
		if stale() {
			t.Errorf("a change to %s made the images stale", f)
		}
	}
	if out, err := s.run(t, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qam", "y"); err != nil {
		t.Fatalf("commit: %v:\n%s", err, out)
	}
	if stale() {
		t.Error("committing the built sources made the images stale")
	}

	for _, f := range []string{
		"go.sum", "pkg/a/a.go", "pkg/b/b.go", "services/tiles/main.go", "deploy/scenarios/s/route.yaml",
		"images/osrm/Dockerfile", "web/src/main.tsx",
	} {
		before, err := os.ReadFile(filepath.Join(s.dir, f))
		s.write(t, f, "changed again\n")
		if !stale() {
			t.Errorf("a change to %s went unnoticed", f)
		}
		if err != nil {
			err = os.Remove(filepath.Join(s.dir, f))
		} else {
			err = os.WriteFile(filepath.Join(s.dir, f), before, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		if stale() {
			t.Errorf("still stale after undoing the change to %s", f)
		}
	}

	if err := os.Remove(filepath.Join(s.dir, "services/tiles/main.go")); err != nil {
		t.Fatal(err)
	}
	if !stale() {
		t.Error("a deleted source file went unnoticed")
	}
}

// install runs the mesh and observability installs of up.sh.
func (s *sandbox) install(t *testing.T) (string, error) {
	t.Helper()
	return s.run(t, "bash", "-c", `set -euo pipefail
CONTEXT=kind-hail PROFILE=oss
source hack/platform.sh
source deploy/platform/versions.env
install_mesh
install_observability`)
}

func (s *sandbox) cached(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(s.dir, "bin/cache/*"))
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := filepath.Glob(filepath.Join(s.dir, "bin/cache/.*"))
	if err != nil {
		t.Fatal(err)
	}
	return append(files, hidden...)
}

// TestSecondInstallNeedsNoInternet installs once with the network, then again
// without it.
func TestSecondInstallNeedsNoInternet(t *testing.T) {
	s := newSandbox(t)
	if out, err := s.install(t); err == nil {
		t.Fatalf("install succeeded with no network and no cache:\n%s", out)
	}
	if files := s.cached(t); len(files) != 0 {
		t.Errorf("a failed download left %v", files)
	}

	s.write(t, "online", "")
	if out, err := s.install(t); err != nil {
		t.Fatalf("install: %v:\n%s", err, out)
	}
	if err := os.Remove(filepath.Join(s.dir, "online")); err != nil {
		t.Fatal(err)
	}
	s.log(t)
	if out, err := s.install(t); err != nil {
		t.Fatalf("install without the network: %v:\n%s", err, out)
	}
	for _, call := range strings.Split(s.log(t), "\n") {
		if strings.HasPrefix(call, "curl ") || strings.HasPrefix(call, "helm pull") || strings.HasPrefix(call, "helm repo") {
			t.Errorf("the second install downloaded: %s", call)
		}
	}
}

// TestCacheRejectsDamagedFiles checks that a cut-off download is not kept, a
// damaged file is downloaded again, a new version is not taken from the old
// one, and a file that does not match its pinned checksum is refused.
func TestCacheRejectsDamagedFiles(t *testing.T) {
	s := newSandbox(t)
	fetch := func(version string) (string, error) {
		return s.run(t, "bash", "-c", `set -euo pipefail
source hack/platform.sh
file="$(cached_file "crds-$1.yaml" curl -fsSL -o "crds-$1.yaml" "https://example.com/$1")"
cat "$file"`, "bash", version)
	}

	s.write(t, "partial", "")
	if out, err := fetch("v1"); err == nil {
		t.Errorf("a cut-off download was used:\n%s", out)
	}
	if files := s.cached(t); len(files) != 0 {
		t.Errorf("a cut-off download left %v", files)
	}
	if err := os.Remove(filepath.Join(s.dir, "partial")); err != nil {
		t.Fatal(err)
	}

	s.write(t, "online", "")
	for _, v := range []string{"v1", "v2"} {
		if out, err := fetch(v); err != nil || !strings.HasSuffix(out, "https://example.com/"+v+"\n") {
			t.Fatalf("%s: %v:\n%s", v, err, out)
		}
	}

	s.write(t, "bin/cache/crds-v1.yaml", "https://exam")
	if out, err := fetch("v1"); err != nil || !strings.HasSuffix(out, "https://example.com/v1\n") {
		t.Errorf("damaged file: %v:\n%s", err, out)
	}

	s.write(t, "deploy/platform/checksums.txt", strings.Repeat("0", 64)+"  crds-v1.yaml\n")
	if out, err := fetch("v1"); err == nil || !strings.Contains(out, "crds-v1.yaml does not match its checksum") {
		t.Errorf("checksum mismatch: err %v:\n%s", err, out)
	}
	if out, err := fetch("v2"); err != nil {
		t.Errorf("unlisted file: %v:\n%s", err, out)
	}
}

// TestSourceArchiveIsRefused checks the scripts that hash the sources say
// they need a git clone, before they touch the cluster.
func TestSourceArchiveIsRefused(t *testing.T) {
	const message = "ERROR: Hail must be built from a git clone, not a source archive."
	for _, c := range []struct{ name, script string }{
		{"make images", "hack/images.sh"},
		{"make up", "hack/up.sh"},
		{"data tag", "hack/data-tag.sh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSandbox(t)
			if err := os.RemoveAll(filepath.Join(s.dir, ".git")); err != nil {
				t.Fatal(err)
			}
			out, err := s.run(t, c.script)
			if err == nil || !strings.Contains(out, message) || strings.Contains(out, "fatal:") {
				t.Errorf("err %v, want only %q:\n%s", err, message, out)
			}
			if log := s.log(t); log != "" {
				t.Errorf("work started:\n%s", log)
			}
		})
	}
}

// TestPublishedVersion checks HAIL_VERSION works with and without the v, and
// anything else stops up.sh before it touches the cluster.
func TestPublishedVersion(t *testing.T) {
	s := newSandbox(t)
	s.write(t, "online", "")
	up := func(version string) (string, string) {
		t.Helper()
		// Fails in the sandbox at the latest once the release is installed.
		out, _ := s.run(t, "env", "HAIL_VERSION="+version, "hack/up.sh")
		return out, s.log(t)
	}
	for _, version := range []string{"v0.1.0", "0.1.0"} {
		if err := os.RemoveAll(filepath.Join(s.dir, "bin/cache")); err != nil {
			t.Fatal(err)
		}
		if out, log := up(version); !strings.Contains(log, "/charts/hail --version 0.1.0\n") {
			t.Errorf("HAIL_VERSION=%s did not pull chart 0.1.0:\n%s\n%s", version, log, out)
		}
	}
	for _, version := range []string{"latest", "1a2b3c4d5e6f"} {
		if out, log := up(version); !strings.Contains(out, `"`+version+`" is not a published version`) || log != "" {
			t.Errorf("HAIL_VERSION=%s: calls %q, output:\n%s", version, log, out)
		}
	}
}

// TestSandboxIgnoresTheCallersRepository checks the throwaway checkouts stay
// apart from the repository a git hook or git rebase --exec names in GIT_DIR.
func TestSandboxIgnoresTheCallersRepository(t *testing.T) {
	caller := t.TempDir()
	t.Setenv("GIT_DIR", caller)
	newSandbox(t)
	files, err := os.ReadDir(caller)
	if err != nil || len(files) != 0 {
		t.Errorf("the sandbox wrote %v into the caller's GIT_DIR (%v)", files, err)
	}
}
