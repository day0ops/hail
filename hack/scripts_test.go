// Package hack_test runs the demo control scripts and make targets against
// stand-ins for kubectl, curl and npx, so no cluster is touched.
package hack_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakes stand in for the tools the targets call. Each logs its arguments.
// kubectl knows one context, $FAKE_CONTEXT.
var fakes = map[string]string{
	"kubectl": `echo "kubectl $*" >>"$FAKE_LOG"
if [[ "$1 $2" == "config get-contexts" ]]; then
  [[ "$3" == "$FAKE_CONTEXT" ]] && exit 0
  exit 1
fi
[[ "$2" == "$FAKE_CONTEXT" ]] || exit 1
case " $* " in
  *" port-forward "*) echo "Forwarding from 127.0.0.1:1 -> 8080"; exec sleep 2 ;;
  *" get secret "*) printf 'cGFzc3dvcmQtbWFya2Vy' ;;
esac`,
	"curl": `echo "curl $*" >>"$FAKE_LOG"
while [[ $# -gt 0 ]]; do
  [[ "$1" == -o ]] && echo '{"durationMs":1,"steps":[{"name":"scenarios","durationMs":1}]}' >"$2"
  shift
done
printf 200`,
	"npx": `echo "npx $* PUBLIC_URL=$PUBLIC_URL" >>"$FAKE_LOG"`,
}

// cleanEnv is the environment without the settings under test, or the variables
// of a calling make or git. With git's, a test would change the real repository.
func cleanEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(name, "GIT_") || slices.Contains([]string{
			"APP_NS", "CLUSTER_NAME", "INFRA_NS", "JAEGER_URL", "KUBE_CONTEXT", "PUBLIC_URL",
			"HAIL_FIXTURE_PASSWORD", "HAIL_GUEST_LOAD", "HAIL_LOCKDOWN", "MAKEFLAGS", "MAKELEVEL", "MFLAGS",
			"SOAK_FILE", "SOAK_MINUTES", "SOAK_NAMESPACES",
		}, name)
	})
}

// run runs a command from the repository root with the fakes first on PATH
// and only env on top of a clean environment. It returns the combined output
// and the fakes' log.
func run(t *testing.T, env []string, name string, args ...string) (string, []string, error) {
	t.Helper()
	return runWith(t, fakes, env, name, args...)
}

// runWith is run with its own set of fakes.
func runWith(t *testing.T, fakes map[string]string, env []string, name string, args ...string) (string, []string, error) {
	t.Helper()
	dir := t.TempDir()
	for tool, script := range fakes {
		if err := os.WriteFile(filepath.Join(dir, tool), []byte("#!/usr/bin/env bash\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "log")
	cmd := exec.Command(name, args...)
	cmd.Dir = ".."
	// A dead PUBLIC_URL unless the case sets one, so a broken guard cannot
	// reach a running demo.
	cmd.Env = append(cleanEnv(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KUBECONFIG=/dev/null",
		"FAKE_LOG="+log,
	)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	logged, readErr := os.ReadFile(log)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return string(out), strings.Split(strings.TrimSpace(string(logged)), "\n"), err
}

// targets are the commands that use a running demo. -o skips the npm
// install.
var targets = map[string][]string{
	"reset":        {"hack/reset.sh"},
	"e2e-lockdown": {"hack/e2e-lockdown.sh"},
	"e2e-ui":       {"make", "-o", "web-deps", "e2e-ui"},
	"e2e":          {"make", "e2e"},
	"e2e-load":     {"make", "e2e-load"},
	"e2e-offline":  {"hack/offline-check.sh"},
	"soak":         {"hack/soak.sh"},
}

func TestUnknownContextFailsBeforeAnything(t *testing.T) {
	for target, c := range targets {
		t.Run(target, func(t *testing.T) {
			out, calls, err := run(t, []string{"KUBE_CONTEXT=does-not-exist", "FAKE_CONTEXT=kind-hail", "PUBLIC_URL=http://127.0.0.1:1"}, c[0], c[1:]...)
			if err == nil {
				t.Errorf("succeeded, want a failure; output:\n%s", out)
			}
			if !strings.Contains(out, `no kubectl context named "does-not-exist"`) {
				t.Errorf("output does not name the context:\n%s", out)
			}
			if len(calls) != 1 || calls[0] != "kubectl config get-contexts does-not-exist" {
				t.Errorf("calls %q, want only the context check", calls)
			}
		})
	}
}

func TestResetTarget(t *testing.T) {
	for _, c := range []struct {
		name                      string
		env                       []string
		context, namespace, about string
	}{
		{"defaults", nil, "kind-hail", "rideshare", "http://localhost:8080"},
		{"cluster name", []string{"CLUSTER_NAME=other"}, "kind-other", "rideshare", "http://localhost:8080"},
		{
			"context wins", []string{"CLUSTER_NAME=other", "KUBE_CONTEXT=cloud", "APP_NS=apps", "PUBLIC_URL=https://hail.example.com"},
			"cloud", "apps", "https://hail.example.com",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, calls, err := run(t, append([]string{"FAKE_CONTEXT=" + c.context}, c.env...), "hack/reset.sh")
			if err != nil {
				t.Fatalf("%v:\n%s", err, out)
			}
			if want := "Target: context " + c.context + ", public URL " + c.about; !strings.HasPrefix(out, want+"\n") {
				t.Errorf("output does not start with %q:\n%s", want, out)
			}
			want := "kubectl --context " + c.context + " -n " + c.namespace + " port-forward svc/ops-api :80"
			if len(calls) < 2 || calls[1] != want {
				t.Errorf("calls %q, want the second to be %q", calls, want)
			}
		})
	}
}

func TestBrowserTarget(t *testing.T) {
	out, calls, err := run(t, []string{
		"FAKE_CONTEXT=cloud", "KUBE_CONTEXT=cloud", "INFRA_NS=infra", "PUBLIC_URL=https://hail.example.com",
	}, "make", "-o", "web-deps", "e2e-ui")
	if err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	for _, want := range []string{
		"kubectl --context cloud -n infra get secret keycloak-credentials -o jsonpath={.data.FIXTURE_PASSWORD}",
		"npx playwright test -c e2e/playwright.config.ts PUBLIC_URL=https://hail.example.com",
	} {
		if !strings.Contains(strings.Join(calls, "\n"), want) {
			t.Errorf("calls %q, want %q", calls, want)
		}
	}
	if !strings.Contains(out, "Target: context cloud, public URL https://hail.example.com") {
		t.Errorf("output does not name the target:\n%s", out)
	}
	if strings.Contains(out, "password-marker") || strings.Contains(out, "cGFzc3dvcmQtbWFya2Vy") {
		t.Error("output contains the password")
	}
}

func TestChartVersion(t *testing.T) {
	for tag, want := range map[string]string{
		"v0.1.0":           "0.1.0",
		"sha-b671704de539": "0.0.0-sha-b671704de539",
	} {
		out, _, err := run(t, nil, "bash", "-c", `source hack/lib.sh && chart_version "$1"`, "bash", tag)
		if got := strings.TrimSpace(out); err != nil || got != want {
			t.Errorf("chart_version %s = %q, %v; want %q", tag, got, err, want)
		}
	}
}

// TestChartVersionRejectsOtherTags covers a tag that no published chart has.
func TestChartVersionRejectsOtherTags(t *testing.T) {
	for _, tag := range []string{"0.1.0", "latest"} {
		out, _, err := run(t, nil, "bash", "-c", `source hack/lib.sh && chart_version "$1"`, "bash", tag)
		if err == nil || !strings.Contains(out, `"`+tag+`" is not a published version`) {
			t.Errorf("chart_version %s: err %v, output %q", tag, err, out)
		}
	}
}
