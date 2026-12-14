package gazetteer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/osrm"
)

func loadSample(t *testing.T) *Index {
	t.Helper()
	idx, err := LoadFile("testdata/sample.jsonl")
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	return idx
}

func labels(es []Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Label
	}
	return out
}

type fakeSnapper struct {
	place  events.Place
	street string
	err    error
	calls  int
}

func (f *fakeSnapper) Nearest(context.Context, events.Place) (events.Place, string, error) {
	f.calls++
	return f.place, f.street, f.err
}

func TestLoadDropsOutsideServiceAreaAndBlankLines(t *testing.T) {
	in := `{"label":"Oakland Cafe","kind":"poi","category":"cafe","lat":37.8044,"lng":-122.2712}

{"label":"Ferry Building","kind":"poi","category":"attraction","lat":37.7955,"lng":-122.3937}
`
	idx, err := Load(strings.NewReader(in))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if idx.Len() != 1 {
		t.Fatalf("Len = %d, want 1", idx.Len())
	}
}

func TestLoadRejectsMalformedLine(t *testing.T) {
	if _, err := Load(strings.NewReader("not json\n")); err == nil {
		t.Fatal("Load accepted a malformed line")
	}
}

func TestSearchPrefixAcrossTokens(t *testing.T) {
	got := loadSample(t).Search("mark st", nil, 20)
	want := map[string]bool{"1355 Market St": true, "1250 Market St": true, "2000 Market St": true}
	found := map[string]bool{}
	for _, l := range labels(got) {
		found[l] = true
	}
	for l := range want {
		if !found[l] {
			t.Errorf("missing %q in %v", l, labels(got))
		}
	}
}

func TestSearchMatchesEveryToken(t *testing.T) {
	got := loadSample(t).Search("ferry market", nil, 20)
	if len(got) != 1 || got[0].Label != "Ferry Plaza Farmers Market" {
		t.Fatalf("got %v", labels(got))
	}
}

func TestSearchCaseAndPunctuationInsensitive(t *testing.T) {
	idx := loadSample(t)
	for _, q := range []string{"ST. MARY'S", "st marys", "  st,   mary's  "} {
		got := idx.Search(q, nil, 5)
		if len(got) == 0 || got[0].Label != "St. Mary's Cathedral" {
			t.Errorf("Search(%q) = %v", q, labels(got))
		}
	}
	if got := idx.Search("cafe zoe", nil, 5); len(got) != 0 {
		t.Errorf("accent folding is not supported, got %v", labels(got))
	}
	if got := idx.Search("café zoë", nil, 5); len(got) != 1 {
		t.Errorf("Search(café zoë) = %v", labels(got))
	}
}

func TestSearchRanksExactPrefixThenPOIThenDistance(t *testing.T) {
	idx := loadSample(t)

	// "ferry": whole-label prefix matches come first, notable before the
	// alphabetically earlier "Ferry Alcatraz". Mid-label matches follow, ranked
	// the same way.
	got := labels(idx.Search("ferry", nil, 20))
	want := []string{"Ferry Building", "Ferry Alcatraz", "Ferry Plaza Farmers Market", "San Francisco Ferry Building", "1 Ferry Building", "100 Ferry Way"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("ferry order = %v, want %v", got, want)
	}

	// Equal rank: nearest first. Mission-side point favors the 2nd Blue Bottle.
	mission := &events.Place{Lat: 37.7764, Lng: -122.4233}
	es := idx.Search("blue bottle", mission, 2)
	if len(es) != 2 || es[0].Lat != 37.7764 {
		t.Fatalf("nearest-first failed: %+v", es)
	}
	soma := &events.Place{Lat: 37.7826, Lng: -122.4084}
	es = idx.Search("blue bottle", soma, 2)
	if es[0].Lat != 37.7826 {
		t.Fatalf("nearest-first failed from SoMa: %+v", es)
	}
}

func TestSearchLimit(t *testing.T) {
	if got := loadSample(t).Search("market", nil, 2); len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
}

func TestSearchUnicodeAndLongInput(t *testing.T) {
	idx := loadSample(t)
	_ = idx.Search("mark 🙂", nil, 8)
	for _, q := range []string{"🙂", "日本語", strings.Repeat("a", 100), strings.Repeat("é ", 50)} {
		if got := idx.Search(q, nil, 8); len(got) != 0 {
			t.Errorf("Search(%q) = %v, want none", q, labels(got))
		}
	}
}

func TestReverseNearestWithin75m(t *testing.T) {
	idx := loadSample(t)
	snap := &fakeSnapper{}

	// About 20 m north of the Union Square POI.
	e, err := idx.Reverse(context.Background(), events.Place{Lat: 37.78818, Lng: -122.4075}, snap)
	if err != nil {
		t.Fatalf("Reverse: %v", err)
	}
	if e.Label != "Union Square" {
		t.Errorf("label = %q, want Union Square", e.Label)
	}
	if snap.calls != 0 {
		t.Error("OSRM was called although an entry was in range")
	}
}

func TestReverseFallsBackToOSRMStreet(t *testing.T) {
	idx := loadSample(t)
	snap := &fakeSnapper{place: events.Place{Lat: 37.7601, Lng: -122.4401}, street: "Clarendon Avenue"}

	e, err := idx.Reverse(context.Background(), events.Place{Lat: 37.76, Lng: -122.44}, snap)
	if err != nil {
		t.Fatalf("Reverse: %v", err)
	}
	if e.Label != "Clarendon Avenue" || e.Kind != KindStreet || e.Lat != 37.7601 || e.Lng != -122.4401 {
		t.Errorf("entry = %+v", e)
	}
}

func TestReverseOSRMFailures(t *testing.T) {
	idx := loadSample(t)
	p := events.Place{Lat: 37.76, Lng: -122.44}

	_, err := idx.Reverse(context.Background(), p, &fakeSnapper{err: osrm.ErrNoRoute})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("no route: err = %v, want ErrNotFound", err)
	}
	_, err = idx.Reverse(context.Background(), p, &fakeSnapper{street: ""})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("unnamed street: err = %v, want ErrNotFound", err)
	}
	_, err = idx.Reverse(context.Background(), p, &fakeSnapper{err: osrm.ErrUnavailable})
	if !errors.Is(err, osrm.ErrUnavailable) {
		t.Errorf("unavailable: err = %v, want ErrUnavailable", err)
	}
}

func TestSearchTransit(t *testing.T) {
	idx := loadSample(t)
	if got := idx.Search("powell", nil, 3); len(got) == 0 || got[0].Category != "station" {
		t.Errorf("powell = %v", labels(got))
	}
	if got := idx.Search("caltrain", nil, 3); len(got) != 1 || got[0].Category != "station" {
		t.Errorf("caltrain = %v", labels(got))
	}
}

func TestSearchRepeatedTokenDoesNotDoubleMatch(t *testing.T) {
	idx, err := Load(strings.NewReader(`{"label":"Stockton","kind":"poi","category":"cafe","lat":37.7955,"lng":-122.3937}
{"label":"St Stephen St","kind":"address","category":"","lat":37.7955,"lng":-122.3937}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := labels(idx.Search("st st", nil, 5))
	if len(got) != 1 || got[0] != "St Stephen St" {
		t.Errorf("st st = %v, want only the two-token label", got)
	}
}
