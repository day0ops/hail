package testutil

import (
	"os/exec"
	"strings"
	"testing"
)

// TestImagesMatchVersions checks that integration tests run the servers that
// versions.env pins.
func TestImagesMatchVersions(t *testing.T) {
	out, err := exec.Command("bash", "-c",
		`source ../../deploy/platform/versions.env && echo "$NATS_IMAGE" "$POSTGRES_IMAGE"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := natsImage+" "+postgresImage, strings.TrimSpace(string(out)); got != want {
		t.Errorf("test images %q, versions.env has %q", got, want)
	}
}
