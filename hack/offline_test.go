package hack_test

import (
	"strings"
	"testing"
)

// offlineFakes stand in for a two-node kind cluster. podman logs which
// action each node ran.
var offlineFakes = map[string]string{
	"kubectl": `[[ "$1 $2" == "config get-contexts" ]] && exit 0
echo "Forwarding from 127.0.0.1:1 -> 8080"; exec sleep 2`,
	"kind": `printf 'hail-control-plane\nhail-worker\n'`,
	"curl": `while [[ "$1" != -o ]]; do shift; done
echo "{\"state\":\"$FAKE_TILES\"}" >"$2"
printf 200`,
	"podman": `echo "$3 ${!#}" >>"$FAKE_LOG"
cat >/dev/null
[[ "$3 ${!#}" != "$FAKE_BROKEN" ]]`,
	"make": `echo "make $*" >>"$FAKE_LOG"
[[ "$1" != "$FAKE_FAILS" ]] || exit 1
[[ "$1" != "$FAKE_KILLS" ]] || kill "$PPID"`,
}

// TestOfflineCheckAlwaysUnblocks checks that every node is unblocked last,
// however the run ends.
func TestOfflineCheckAlwaysUnblocks(t *testing.T) {
	for _, c := range []struct {
		name, env string
		makes     []string
		fail      bool
	}{
		{"passes", "", []string{"make up", "make e2e", "make e2e-ui"}, false},
		{"up fails", "FAKE_FAILS=up", []string{"make up"}, true},
		{"e2e fails", "FAKE_FAILS=e2e", []string{"make up", "make e2e", "make e2e-ui"}, true},
		{"killed", "FAKE_KILLS=e2e", []string{"make up", "make e2e"}, true},
		{"one node not blocked", "FAKE_BROKEN=hail-worker block", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := []string{"KIND_EXPERIMENTAL_PROVIDER=podman", "FAKE_TILES=warm"}
			if c.env != "" {
				env = append(env, c.env)
			}
			out, calls, err := runWith(t, offlineFakes, env, "hack/offline-check.sh")
			if (err != nil) != c.fail {
				t.Errorf("err %v, want failure %t", err, c.fail)
			}
			want := []string{
				"hail-control-plane unblock", "hail-worker unblock",
				"hail-control-plane block", "hail-worker block",
			}
			want = append(want, c.makes...)
			want = append(want,
				"hail-control-plane count", "hail-worker count",
				"hail-control-plane unblock", "hail-worker unblock")
			if got := strings.Join(calls, "\n"); got != strings.Join(want, "\n") {
				t.Errorf("calls:\n%s\nwant:\n%s\noutput:\n%s", got, strings.Join(want, "\n"), out)
			}
		})
	}
}

func TestOfflineCheckRefusals(t *testing.T) {
	for _, c := range []struct{ name, context, tiles, want string }{
		{"another cluster", "east", "warm", "kind cluster only"},
		{"cold tiles", "kind-hail", "cold", "tile cache is not warm"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, calls, err := runWith(t, offlineFakes, []string{
				"KIND_EXPERIMENTAL_PROVIDER=podman", "KUBE_CONTEXT=" + c.context, "FAKE_TILES=" + c.tiles,
			}, "hack/offline-check.sh")
			if err == nil || !strings.Contains(out, c.want) {
				t.Errorf("err %v, want a failure with %q:\n%s", err, c.want, out)
			}
			if len(calls) != 1 || calls[0] != "" {
				t.Errorf("calls %q, want none", calls)
			}
		})
	}
}
