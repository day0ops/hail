// Package gazetteer is the in-memory place index behind the places
// service: token-prefix search over address and POI labels, and
// nearest-entry reverse lookup.
package gazetteer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/osrm"
)

// Entry kinds. KindStreet is only produced by Reverse's OSRM fallback.
const (
	KindAddress = "address"
	KindPOI     = "poi"
	KindStreet  = "street"
)

// reverseRadiusM is how close a gazetteer entry must be to a clicked point
// for Reverse to use it instead of asking OSRM for the street.
const reverseRadiusM = 75

// metersPerDegreeLat bounds the cheap latitude prefilter in Reverse.
const metersPerDegreeLat = 111000.0

// ErrNotFound is returned by Reverse when no entry is in range and OSRM
// cannot name a street either.
var ErrNotFound = errors.New("gazetteer: nothing near that point")

// Entry is one searchable place.
type Entry struct {
	Label    string  `json:"label"`
	Kind     string  `json:"kind"`
	Category string  `json:"category"`
	Lat      float64 `json:"lat"`
	Lng      float64 `json:"lng"`
	// Notable marks a well-known POI (the data carries a wikidata or
	// wikipedia tag). It only affects ranking and is not sent to clients.
	Notable bool `json:"-"`
}

// record is one line of the data file: an Entry plus the notable flag.
type record struct {
	Entry
	Notable bool `json:"notable"`
}

// Snapper snaps a point to the nearest road and names the street.
// *osrm.Client implements it.
type Snapper interface {
	Nearest(ctx context.Context, p events.Place) (events.Place, string, error)
}

// Index is an immutable gazetteer, safe for concurrent use.
type Index struct {
	entries []Entry
	// norm is the normalized label of each entry, parallel to entries.
	norm []string
	// tokens is the sorted set of distinct label tokens; postings[i] lists
	// the entries containing tokens[i].
	tokens   []string
	postings [][]int32
}

// LoadFile reads a gazetteer JSON Lines file, see Load.
func LoadFile(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("gazetteer: open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return Load(f)
}

// Load builds an Index from JSON Lines entries, skipping blank lines and
// entries outside geo.ServiceArea.
func Load(r io.Reader) (*Index, error) {
	idx := &Index{}
	byToken := map[string][]int32{}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; sc.Scan(); line++ {
		if len(strings.TrimSpace(sc.Text())) == 0 {
			continue
		}
		var rec record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return nil, fmt.Errorf("gazetteer: line %d: %w", line, err)
		}
		e := rec.Entry
		e.Notable = rec.Notable
		if !geo.Contains(events.Place{Lat: e.Lat, Lng: e.Lng}) {
			continue
		}
		toks := tokenize(e.Label)
		if len(toks) == 0 {
			continue
		}
		id := int32(len(idx.entries))
		idx.entries = append(idx.entries, e)
		idx.norm = append(idx.norm, strings.Join(toks, " "))
		seen := map[string]bool{}
		for _, t := range toks {
			if !seen[t] {
				seen[t] = true
				byToken[t] = append(byToken[t], id)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("gazetteer: read: %w", err)
	}

	idx.tokens = make([]string, 0, len(byToken))
	for t := range byToken {
		idx.tokens = append(idx.tokens, t)
	}
	sort.Strings(idx.tokens)
	idx.postings = make([][]int32, len(idx.tokens))
	for i, t := range idx.tokens {
		idx.postings[i] = byToken[t]
	}
	return idx, nil
}

// Len is the number of indexed entries.
func (x *Index) Len() int { return len(x.entries) }

// apostropheStripper joins "Mary's" into "marys" instead of splitting it.
var apostropheStripper = strings.NewReplacer("'", "", "\u2019", "")

// tokenize lowercases s, drops apostrophes and splits it on anything that is
// not a letter or digit.
func tokenize(s string) []string {
	return strings.FieldsFunc(apostropheStripper.Replace(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// Search returns up to limit entries whose labels match every token of q
// as a prefix. Results rank by whole-label prefix match, then notable
// entries, then POIs before addresses, then distance to near (when non-nil), then label.
func (x *Index) Search(q string, near *events.Place, limit int) []Entry {
	qt := tokenize(q)
	if len(qt) == 0 || limit < 1 {
		return nil
	}

	// hits[id] counts how many leading query tokens entry id has matched.
	// This only narrows candidates: one label token can satisfy several
	// query tokens here, so distinctTokens re-checks each candidate.
	hits := make([]uint8, len(x.entries))
	for i, t := range qt {
		start := sort.SearchStrings(x.tokens, t)
		for j := start; j < len(x.tokens) && strings.HasPrefix(x.tokens[j], t); j++ {
			for _, id := range x.postings[j] {
				if hits[id] == uint8(i) {
					hits[id]++
				}
			}
		}
	}

	type match struct {
		id     int32
		prefix bool
		dist   float64
	}
	phrase := strings.Join(qt, " ")
	var matches []match
	for id, h := range hits {
		if int(h) != len(qt) || !distinctTokens(x.norm[id], qt) {
			continue
		}
		m := match{id: int32(id), prefix: strings.HasPrefix(x.norm[id], phrase)}
		if near != nil {
			m.dist = geo.HaversineMeters(*near, events.Place{Lat: x.entries[id].Lat, Lng: x.entries[id].Lng})
		}
		matches = append(matches, m)
	}

	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.prefix != b.prefix {
			return a.prefix
		}
		ea, eb := x.entries[a.id], x.entries[b.id]
		if ea.Notable != eb.Notable {
			return ea.Notable
		}
		if (ea.Kind == KindPOI) != (eb.Kind == KindPOI) {
			return ea.Kind == KindPOI
		}
		if a.dist != b.dist {
			return a.dist < b.dist
		}
		if ea.Label != eb.Label {
			return ea.Label < eb.Label
		}
		return a.id < b.id
	})

	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]Entry, len(matches))
	for i, m := range matches {
		out[i] = x.entries[m.id]
	}
	return out
}

// distinctTokens reports whether every query token prefix-matches its own
// label token, so "st st" does not match the single-token label "Stockton".
// Greedy, longest query token first.
func distinctTokens(norm string, qt []string) bool {
	if len(qt) == 1 {
		return true
	}
	sorted := append([]string(nil), qt...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	labelToks := strings.Fields(norm)
	used := make([]bool, len(labelToks))
next:
	for _, q := range sorted {
		for i, lt := range labelToks {
			if !used[i] && strings.HasPrefix(lt, q) {
				used[i] = true
				continue next
			}
		}
		return false
	}
	return true
}

// Reverse labels p with the nearest entry within 75 m. Otherwise it asks
// snap for the nearest street and returns that as a KindStreet entry at the
// snapped point. It returns ErrNotFound if snap has no street either, and
// snap's error for any other failure.
func (x *Index) Reverse(ctx context.Context, p events.Place, snap Snapper) (Entry, error) {
	maxDLat := reverseRadiusM / metersPerDegreeLat
	best, bestDist := -1, float64(reverseRadiusM)
	for i, e := range x.entries {
		if d := e.Lat - p.Lat; d > maxDLat || d < -maxDLat {
			continue
		}
		if d := geo.HaversineMeters(p, events.Place{Lat: e.Lat, Lng: e.Lng}); d <= bestDist {
			best, bestDist = i, d
		}
	}
	if best >= 0 {
		return x.entries[best], nil
	}

	snapped, street, err := snap.Nearest(ctx, p)
	if errors.Is(err, osrm.ErrNoRoute) {
		return Entry{}, ErrNotFound
	}
	if err != nil {
		return Entry{}, fmt.Errorf("gazetteer: snap to street: %w", err)
	}
	if street == "" {
		return Entry{}, ErrNotFound
	}
	return Entry{Label: street, Kind: KindStreet, Lat: snapped.Lat, Lng: snapped.Lng}, nil
}
