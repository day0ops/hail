//go:build e2e

package e2e

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The deployment under test, from the settings the Makefile documents.
var (
	// gatewayURL is the public ingress; by default the node port kind maps to
	// the host.
	gatewayURL = strings.TrimSuffix(cmp.Or(os.Getenv("PUBLIC_URL"), "http://localhost:8080"), "/")
	appNS      = cmp.Or(os.Getenv("APP_NS"), "rideshare")
	infraNS    = cmp.Or(os.Getenv("INFRA_NS"), "rideshare-infra")
	// jaegerURL is the Jaeger v2 query API; empty skips the trace check.
	jaegerURL = jaegerFromEnv()
)

func jaegerFromEnv() string {
	if v, set := os.LookupEnv("JAEGER_URL"); set {
		return strings.TrimSuffix(v, "/")
	}
	return "http://localhost:8082"
}

// kubeContext is the kubectl context of the cluster under test.
func kubeContext() string {
	return cmp.Or(os.Getenv("KUBE_CONTEXT"), "kind-"+cmp.Or(os.Getenv("CLUSTER_NAME"), "hail"))
}

// TestMain stops the run before any test touches a cluster or the public URL
// when kubectl does not know the context.
func TestMain(m *testing.M) {
	if err := exec.Command("kubectl", "config", "get-contexts", kubeContext()).Run(); err != nil {
		fmt.Fprintf(os.Stderr, "no kubectl context named %q: %v\n", kubeContext(), err)
		os.Exit(1)
	}
	fmt.Printf("Target: context %s, public URL %s\n", kubeContext(), gatewayURL)
	os.Exit(m.Run())
}
