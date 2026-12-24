package hack_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// soakFakes stand in for a healthy install. The clock moves only when the
// script waits for the next sample. The metrics API exists if $FAKE_METRICS is set,
// and ops-api is down during minute $FAKE_OUTAGE.
var soakFakes = map[string]string{
	"date": `now="$(cat "$FAKE_CLOCK" 2>/dev/null || echo 1000)"
[[ "$1" == +%s ]] && echo "$now" || echo stamp`,
	"sleep": `[[ "$1" == *.* ]] && exec /bin/sleep "$1"
echo "$(($(date +%s) + $1))" >"$FAKE_CLOCK"`,
	"kubectl": `[[ "$1 $2" == "config get-contexts" ]] && exit 0
[[ "$2" == "$FAKE_CONTEXT" ]] || exit 1
case " $* " in
  *" port-forward "*) echo "Forwarding from 127.0.0.1:1 -> 8080"; exec /bin/sleep 2 ;;
  *" -l gateway.networking.k8s.io/gateway-name=ingress "*) printf ingress-1 ;;
  *" -n rideshare get pods "*) cat <<'JSON'
{"items":[
  {"metadata":{"uid":"u1","name":"web-1","namespace":"rideshare"},
   "status":{"containerStatuses":[{"restartCount":1}],"initContainerStatuses":[{"restartCount":2}]}},
  {"metadata":{"uid":"u2","name":"setup-1","namespace":"rideshare","ownerReferences":[{"kind":"Job"}]},"status":{}}
]}
JSON
    ;;
  *" get pods "*) echo '{"items":[]}' ;;
  *" get nodes "*) printf 'node-a node-b' ;;
  *" /apis/metrics.k8s.io/v1beta1/pods "*) [[ -n "$FAKE_METRICS" ]] ;;
  *" /apis/metrics.k8s.io/v1beta1/namespaces/rideshare/pods "*)
    echo '{"items":[{"metadata":{"name":"web-1","namespace":"rideshare"},"containers":[{"usage":{"cpu":"2500000n","memory":"1024Ki"}},{"usage":{"cpu":"1m","memory":"1Mi"}}]}]}' ;;
  *" /apis/metrics.k8s.io/"*) echo '{"items":[]}' ;;
  *" /api/v1/nodes/node-a/proxy/stats/summary "*) echo '{"pods":[
    {"podRef":{"name":"web-1","namespace":"rideshare"},"containers":[{"cpu":{"usageNanoCores":3500000},"memory":{"workingSetBytes":2000000}},{"memory":{"workingSetBytes":97152}}]},
    {"podRef":{"name":"other","namespace":"kube-system"},"containers":[]}]}' ;;
  *" /api/v1/nodes/node-b/proxy/stats/summary "*) echo '{"pods":[]}' ;;
  *":9091/proxy/stats/prometheus "*)
    echo 'envoy_http_downstream_rq_xx{envoy_response_code_class="5",envoy_http_conn_manager_prefix="http_80"} 3'
    echo 'envoy_http_downstream_rq_xx{envoy_response_code_class="5",envoy_http_conn_manager_prefix="https_443"} 4'
    echo 'envoy_http_downstream_rq_xx{envoy_response_code_class="2",envoy_http_conn_manager_prefix="http_80"} 99' ;;
  *) exit 1 ;;
esac`,
	"curl": `[[ "$(($(date +%s) - 1000))" == "$((FAKE_OUTAGE * 60))" ]] && exit 7
url="${*: -1}"
while [[ "$1" != -o ]]; do shift; done
case "$url" in
  */evidence) echo '{"tiles":{"tripsPerMinute":9},"scenarios":{"egress":{"capturesPerMinute":2}}}' >"$2" ;;
  */preflight) echo '{"ok":true,"checks":[{"name":"nats","ok":true,"detail":"connected"}]}' >"$2" ;;
esac
printf 200`,
}

type soakPod struct {
	UID         string  `json:"uid"`
	Pod         string  `json:"pod"`
	Restarts    int     `json:"restarts"`
	MemoryBytes float64 `json:"memoryBytes"`
	CPU         float64 `json:"cpuMillicores"`
}

type soakPreflight struct {
	OK     bool     `json:"ok"`
	Failed []string `json:"failed"`
}

type soakSample struct {
	T             int            `json:"t"`
	Pods          []soakPod      `json:"pods"`
	Usage         bool           `json:"usage"`
	PaidPerMinute *int           `json:"paidPerMinute"`
	Preflight     *soakPreflight `json:"preflight"`
	Ingress5xx    *int           `json:"ingress5xx"`
}

func TestSoakSamples(t *testing.T) {
	for _, c := range []struct {
		name, metrics, minutes, outage string
		samples                        int
		want                           []string
	}{
		{"kubelet", "", "3", "-1", 4, []string{"PASS  samples: 4 of 4", "SKIP  memory", "INFO  ingress 5xx: 0"}},
		{"metrics API", "1", "1", "-1", 2, []string{"memory from the metrics API"}},
		{"one failed sample", "", "5", "2", 6, []string{"PASS  samples: 5 of 6 complete over 5 min, longest gap 120 s", "PASS  preflight: green in all 5 reads"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "soak.jsonl")
			out, _, err := runWith(t, soakFakes, []string{
				"FAKE_CONTEXT=kind-hail", "FAKE_CLOCK=" + filepath.Join(dir, "clock"), "FAKE_METRICS=" + c.metrics,
				"FAKE_OUTAGE=" + c.outage, "SOAK_FILE=" + file, "SOAK_MINUTES=" + c.minutes,
			}, "hack/soak.sh")
			if err != nil {
				t.Fatalf("%v:\n%s", err, out)
			}
			for _, want := range c.want {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != c.samples {
				t.Fatalf("%d samples, want %d", len(lines), c.samples)
			}
			var s soakSample
			if err := json.Unmarshal([]byte(lines[1]), &s); err != nil {
				t.Fatal(err)
			}
			if want := (soakPod{"u1", "rideshare/web-1", 3, 2097152, 3.5}); len(s.Pods) != 1 || s.Pods[0] != want {
				t.Errorf("pods %+v, want only %+v", s.Pods, want)
			}
			if s.T != 60 || s.PaidPerMinute == nil || *s.PaidPerMinute != 2 || s.Ingress5xx == nil || *s.Ingress5xx != 7 {
				t.Errorf("second sample %s, want t 60, 2 paid a minute and 7 ingress 5xx", lines[1])
			}
		})
	}
}

func TestSoakVerdict(t *testing.T) {
	for _, c := range []struct {
		name string
		// change edits minute m's sample of an hour with nothing wrong.
		change func(m int, s *soakSample)
		// fails is the one criterion that must fail, with its detail.
		fails, detail string
	}{
		{"healthy", func(int, *soakSample) {}, "", ""},
		{"restart", func(m int, s *soakSample) {
			if m >= 30 {
				s.Pods[0].Restarts = 1
			}
		}, "restarts", "rideshare/web-1 restarted"},
		{"pod replaced under the same name", func(m int, s *soakSample) {
			if m >= 30 {
				s.Pods[1].UID = "u9"
			}
		}, "restarts", "rideshare-infra/nats-0 is new"},
		{"five minutes without a completed trip", func(m int, s *soakSample) {
			if m >= 21 && m <= 25 {
				*s.PaidPerMinute = 0
			}
		}, "trips", "before minute 25"},
		{"four minutes without a completed trip", func(m int, s *soakSample) {
			if m >= 21 && m <= 24 {
				*s.PaidPerMinute = 0
			}
		}, "", ""},
		{"preflight red once", func(m int, s *soakSample) {
			if m == 7 {
				s.Preflight = &soakPreflight{Failed: []string{"nats: no answer"}}
			}
		}, "preflight", "minute 7: nats: no answer"},
		{"memory up 21%", func(m int, s *soakSample) {
			if m >= 50 {
				s.Pods[0].MemoryBytes *= 1.21
			}
		}, "memory", "rideshare/web-1 grew 21%"},
		{"memory up 19%", func(m int, s *soakSample) {
			if m >= 50 {
				s.Pods[0].MemoryBytes *= 1.19
			}
		}, "", ""},
		{"memory high only while warming up", func(m int, s *soakSample) {
			if m < 10 {
				s.Pods[0].MemoryBytes /= 2
			}
		}, "", ""},
		{"one sample lost", func(m int, s *soakSample) {
			if m == 40 {
				*s = soakSample{T: s.T}
			}
		}, "", ""},
		{"two samples lost in a row", func(m int, s *soakSample) {
			if m == 40 || m == 41 {
				*s = soakSample{T: s.T}
			}
		}, "samples", "longest gap 180 s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var lines []string
			for m := range 61 {
				paid, errors := 2, 10
				s := soakSample{
					T: m * 60, Usage: true, PaidPerMinute: &paid, Ingress5xx: &errors,
					Preflight: &soakPreflight{OK: true},
					Pods: []soakPod{
						{UID: "u1", Pod: "rideshare/web-1", MemoryBytes: 50e6},
						{UID: "u2", Pod: "rideshare-infra/nats-0", Restarts: 2, MemoryBytes: 90e6},
					},
				}
				c.change(m, &s)
				b, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, string(b))
			}
			file := filepath.Join(t.TempDir(), "soak.jsonl")
			if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, _, err := run(t, nil, "hack/soak.sh", "verdict", file)
			if (err != nil) != (c.fails != "") {
				t.Errorf("err %v, want failure %t", err, c.fails != "")
			}
			for _, criterion := range []string{"samples", "restarts", "trips", "preflight", "memory"} {
				want := fmt.Sprintf("PASS  %s: ", criterion)
				if criterion == c.fails {
					want = fmt.Sprintf("FAIL  %s: ", criterion)
				}
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q", want)
				}
			}
			if !strings.Contains(out, c.detail) {
				t.Errorf("output lacks %q", c.detail)
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}

func TestSoakVerdictOnNoSamples(t *testing.T) {
	file := filepath.Join(t.TempDir(), "soak.jsonl")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := run(t, nil, "hack/soak.sh", "verdict", file); err == nil {
		t.Errorf("an empty file passed:\n%s", out)
	}
}
