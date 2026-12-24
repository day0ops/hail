package hack_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeOsmium stands in for osmium: every command writes the fixture that
// matches its output file.
const fakeOsmium = `#!/usr/bin/env bash
while [[ $# -gt 0 ]]; do
  if [[ "$1" == -o ]]; then
    case "$2" in
      *.geojsonseq) cp "$FIXTURES/features" "$2" ;;
      *.opl) cp "$FIXTURES/stop_areas" "$2" ;;
    esac
  fi
  shift
done
`

func point(id, props string, lat, lng float64) string {
	return fmt.Sprintf("\x1e"+`{"type":"Feature","id":%q,"geometry":{"type":"Point","coordinates":[%.6f,%.6f]},"properties":{%s}}`+"\n", id, lng, lat, props)
}

// gazetteer runs the places-data extraction on features and OPL stop area
// relations and returns its output lines.
func gazetteer(t *testing.T, features, stopAreas []string) []string {
	t.Helper()
	out, msg, err := extract(t, features, stopAreas, "1")
	if err != nil {
		t.Fatalf("extract.sh: %v:\n%s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// extract runs extract.sh on the fixtures with any extra arguments. It
// returns the output file and what the script printed.
func extract(t *testing.T, features, stopAreas []string, args ...string) (out, msg string, err error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"osmium":     fakeOsmium,
		"features":   strings.Join(features, ""),
		"stop_areas": strings.Join(stopAreas, ""),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	out = filepath.Join(dir, "out.jsonl")
	cmd := exec.Command("bash", append([]string{"../images/places-data/extract.sh", "in.osm.pbf", out}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "FIXTURES="+dir)
	printed, err := cmd.CombinedOutput()
	return out, string(printed), err
}

// TestGazetteerTooSmall fails the image build when the extraction finds next
// to nothing, as it would if osmium changed its export format.
func TestGazetteerTooSmall(t *testing.T) {
	cafe := point("n1", `"amenity":"cafe","name":"Blue Bottle"`, 37.7826, -122.4084)
	for _, c := range []struct {
		name     string
		features []string
		args     []string
		want     string
	}{
		{"default floor", []string{cafe}, nil, "ERROR: the gazetteer has 1 entries, want at least 10000"},
		{"no entries", nil, []string{"1"}, "ERROR: the gazetteer has 0 entries, want at least 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, msg, err := extract(t, c.features, nil, c.args...); err == nil || !strings.Contains(msg, c.want) {
				t.Errorf("err %v, want %q:\n%s", err, c.want, msg)
			}
		})
	}
}

func wantLines(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestGazetteerTransit keeps the station and the stop area, not the stops
// and platforms the area groups, and places the area between them.
func TestGazetteerTransit(t *testing.T) {
	got := gazetteer(t, []string{
		point("n1", `"public_transport":"stop_position","name":"Van Ness & Union"`, 37.7984, -122.4238),
		point("n2", `"public_transport":"platform","name":"Union & Van Ness"`, 37.7986, -122.4242),
		// Closed way 3.
		point("a6", `"public_transport":"platform","name":"Bay 1"`, 37.7988, -122.4240),
		point("n4", `"public_transport":"stop_position","railway":"tram_stop","name":"Powell Street"`, 37.7845, -122.4077),
		point("n5", `"public_transport":"station","railway":"station","name":"Powell Street"`, 37.7844, -122.4079),
		point("n6", `"public_transport":"stop_position","amenity":"ferry_terminal","name":"Ferry Alcatraz"`, 37.8070, -122.4042),
	}, []string{
		"r10 v1 dV c0 t i0 u Tname=Van%20%Ness%20%%26%%20%Union,public_transport=stop_area Mn1@stop,n2@platform,w3@platform,n99@\n",
		// The station above already covers it.
		"r11 v1 dV c0 t i0 u Tname=Powell%20%Street,public_transport=stop_area Mn4@stop\n",
		"r12 v1 dV c0 t i0 u Tpublic_transport=stop_area Mn1@stop\n",
		"r13 v1 dV c0 t i0 u Tname=Nowhere,public_transport=stop_area Mn99@stop\n",
	})
	wantLines(t, got, []string{
		`{"label":"Ferry Alcatraz","kind":"poi","category":"ferry_terminal","lat":37.807,"lng":-122.4042}`,
		`{"label":"Powell Street","kind":"poi","category":"station","lat":37.7844,"lng":-122.4079}`,
		`{"label":"Van Ness & Union","kind":"poi","category":"transit_stop","lat":37.7986,"lng":-122.424}`,
	})
}

// TestGazetteerSplitsAddressLists gives every number of a shared entrance
// its own entry.
func TestGazetteerSplitsAddressLists(t *testing.T) {
	got := gazetteer(t, []string{
		point("n1", `"addr:housenumber":"258; 260;","addr:street":"2nd Avenue"`, 37.7839, -122.4599),
	}, nil)
	wantLines(t, got, []string{
		`{"label":"258 2nd Avenue","kind":"address","category":"","lat":37.7839,"lng":-122.4599}`,
		`{"label":"260 2nd Avenue","kind":"address","category":"","lat":37.7839,"lng":-122.4599}`,
	})
}

// TestGazetteerMergesAcrossGridEdges merges one place mapped twice wherever
// it lies, keeps the notable entry, and keeps places that share a name but
// are far apart.
func TestGazetteerMergesAcrossGridEdges(t *testing.T) {
	got := gazetteer(t, []string{
		// 22 m apart, on both sides of a 0.001 degree rounding edge.
		point("n1", `"tourism":"attraction","name":"Union Square"`, 37.7884, -122.4075),
		point("n2", `"leisure":"park","name":"Union Square","wikidata":"Q1"`, 37.7886, -122.4075),
		// 220 m apart, on both sides of a 0.01 degree edge.
		point("n3", `"addr:housenumber":"1","addr:street":"Market Street"`, 37.7940, -122.3950),
		point("n4", `"addr:housenumber":"1","addr:street":"Market Street"`, 37.7960, -122.3950),
		point("n5", `"amenity":"cafe","name":"Blue Bottle"`, 37.7826, -122.4084),
		point("n6", `"amenity":"cafe","name":"Blue Bottle"`, 37.7764, -122.4233),
	}, nil)
	wantLines(t, got, []string{
		`{"label":"1 Market Street","kind":"address","category":"","lat":37.794,"lng":-122.395}`,
		`{"label":"Blue Bottle","kind":"poi","category":"cafe","lat":37.7826,"lng":-122.4084}`,
		`{"label":"Blue Bottle","kind":"poi","category":"cafe","lat":37.7764,"lng":-122.4233}`,
		`{"label":"Union Square","kind":"poi","category":"park","lat":37.7886,"lng":-122.4075,"notable":true}`,
	})
}
