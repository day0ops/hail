package hack_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type workflow struct {
	Jobs map[string]struct {
		Needs       []string          `json:"needs"`
		Permissions map[string]string `json:"permissions"`
		Steps       []struct {
			Name string `json:"name"`
			Run  string `json:"run"`
		} `json:"steps"`
	} `json:"jobs"`
}

func readWorkflow(t *testing.T, name string) workflow {
	t.Helper()
	data, err := os.ReadFile("../.github/workflows/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return w
}

// fakeGH lists $RELEASES as the published releases, or fails when it is
// "error", and logs everything else.
const fakeGH = `#!/usr/bin/env bash
if [[ "$1 $2" == "release list" ]]; then
  [[ "$RELEASES" == error ]] && exit 1
  printf '%s\n' $RELEASES
else
  echo "gh $*" >>"$FAKE_LOG"
fi
`

// runStep runs the step called name from the tag job of a workflow, as the
// runner does, in dir. It returns the output, the calls to gh and the step's
// outputs.
func runStep(t *testing.T, file, name, dir string, env ...string) (out, calls, outputs string, err error) {
	t.Helper()
	script := ""
	for _, s := range readWorkflow(t, file).Jobs["tag"].Steps {
		if s.Name == name {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatalf("%s: the tag job has no step %q", file, name)
	}
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	log, output := filepath.Join(tmp, "log"), filepath.Join(tmp, "output")
	for _, f := range []string{log, output} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-e", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(), "PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_LOG="+log, "GITHUB_OUTPUT="+output, "GIT_CONFIG_GLOBAL=/dev/null")
	cmd.Env = append(cmd.Env, env...)
	combined, err := cmd.CombinedOutput()
	read := func(f string) string {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	return string(combined), read(log), read(output), err
}

// TestActionsArePinned checks every action is pinned by commit, since a tag
// can be moved to code that then runs with the registry credentials.
func TestActionsArePinned(t *testing.T) {
	uses := regexp.MustCompile(`(?m)^\s*(?:- )?uses: *(.*)$`)
	pinned := regexp.MustCompile(`^[\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("workflows: %v, %v", files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range uses.FindAllStringSubmatch(string(data), -1) {
			if !pinned.MatchString(m[1]) {
				t.Errorf("%s: %q is not pinned by commit with its version in a comment", filepath.Base(f), m[1])
			}
		}
	}
}

// TestPublishedReleaseIsNotOverwritten checks ci on a tag stops when the
// tag's release exists, or when it cannot tell, and that no job which can
// publish runs before that check.
func TestPublishedReleaseIsNotOverwritten(t *testing.T) {
	const step = "Refuse to publish a release twice"
	for _, c := range []struct {
		name, releases string
		want           bool
	}{
		{"new tag", "v0.1.1 v0.1.0", true},
		{"first release", "", true},
		{"published", "v0.1.2 v0.1.0", false},
		{"no answer", "error", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, _, _, err := runStep(t, "ci.yml", step, t.TempDir(), "TAG=v0.1.2", "RELEASES="+c.releases)
			if (err == nil) != c.want {
				t.Errorf("err %v, want success %t:\n%s", err, c.want, out)
			}
		})
	}

	jobs := readWorkflow(t, "ci.yml").Jobs
	var gated func(job string) bool
	gated = func(job string) bool {
		return slices.Contains(jobs[job].Needs, "tag") || slices.ContainsFunc(jobs[job].Needs, gated)
	}
	for _, job := range slices.Sorted(maps.Keys(jobs)) {
		p := jobs[job].Permissions
		if (p["id-token"] == "write" || p["contents"] == "write") && !gated(job) {
			t.Errorf("job %s can publish but does not wait for the tag job", job)
		}
	}
}

// TestReleaseTag checks the release workflow tags the next version, and
// finishes a version whose tag was pushed but never released.
func TestReleaseTag(t *testing.T) {
	git := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "tag.gpgsign=false", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = cleanEnv()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v:\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, c := range []struct {
		name string
		// tags are the tags of the commit before HEAD, headTag is HEAD's.
		tags     []string
		headTag  string
		releases string
		bump     string
		want     string
	}{
		{"first", nil, "", "", "minor", "v0.1.0"},
		{"patch", []string{"v0.1.0"}, "", "v0.1.0", "patch", "v0.1.1"},
		{"major", []string{"v0.1.0", "osm-extract-1"}, "", "v0.1.0", "major", "v1.0.0"},
		{"unreleased tag on HEAD", []string{"v0.1.0"}, "v0.1.1", "v0.1.0", "patch", "v0.1.1"},
		{"released tag on HEAD", []string{"v0.1.0"}, "v0.1.1", "v0.1.1 v0.1.0", "patch", "v0.1.2"},
		{"unreleased tag on an older commit", []string{"v0.1.1"}, "", "v0.1.0", "patch", "v0.1.2"},
		{"no answer", []string{"v0.1.0"}, "v0.1.1", "error", "patch", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			origin, dir := t.TempDir(), t.TempDir()
			git(t, origin, "init", "-q", "--bare")
			git(t, dir, "init", "-q")
			git(t, dir, "remote", "add", "origin", origin)
			git(t, dir, "commit", "-q", "--allow-empty", "-m", "a")
			for _, tag := range c.tags {
				git(t, dir, "tag", tag)
			}
			git(t, dir, "commit", "-q", "--allow-empty", "-m", "b")
			if c.headTag != "" {
				git(t, dir, "tag", c.headTag)
			}
			git(t, dir, "push", "-q", "--tags", "origin", "HEAD")

			out, _, outputs, err := runStep(t, "release.yml", "Choose the version", dir, "BUMP_TYPE="+c.bump, "RELEASES="+c.releases)
			if c.want == "" {
				if err == nil {
					t.Fatalf("chose %q without knowing the releases", outputs)
				}
				return
			}
			if err != nil || outputs != "tag="+c.want {
				t.Fatalf("outputs %q, err %v, want %s:\n%s", outputs, err, c.want, out)
			}
			out, calls, _, err := runStep(t, "release.yml", "Push the tag and publish it", dir, "TAG="+c.want)
			if err != nil || calls != "gh workflow run ci.yml --ref "+c.want {
				t.Errorf("err %v, calls %q:\n%s", err, calls, out)
			}
			if head, tagged := git(t, dir, "rev-parse", "HEAD"), git(t, origin, "rev-parse", c.want); head != tagged {
				t.Errorf("origin has %s at %s, want HEAD %s", c.want, tagged, head)
			}
		})
	}
}
