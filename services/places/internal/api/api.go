// Package api is the places service's HTTP surface: /search and /reverse
// over a gazetteer index.
package api

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/services/places/internal/gazetteer"
)

const (
	defaultLimit = 8
	maxLimit     = 20
	maxQueryLen  = 100
)

// SearchResponse is the body of GET /search.
type SearchResponse struct {
	Results []gazetteer.Entry `json:"results"`
}

// New builds the places handler over idx. snap names the street for points
// that are not near any gazetteer entry.
func New(idx *gazetteer.Index, snap gazetteer.Snapper) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/search", httpx.AllowMethod(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		search(w, r, idx)
	}))
	mux.HandleFunc("/reverse", httpx.AllowMethod(http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		reverse(w, r, idx, snap)
	}))
	return mux
}

func search(w http.ResponseWriter, r *http.Request, idx *gazetteer.Index) {
	query := r.URL.Query()

	q := strings.TrimSpace(query.Get("q"))
	if n := utf8.RuneCountInString(q); n < 1 || n > maxQueryLen {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_query", "q must be 1 to 100 characters")
		return
	}

	limit := defaultLimit
	if s := query.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_limit", "limit must be an integer")
			return
		}
		limit = min(max(n, 1), maxLimit)
	}

	var near *events.Place
	if query.Has("lat") || query.Has("lng") {
		p, ok := parsePoint(query.Get("lat"), query.Get("lng"))
		if !ok {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_location", "lat and lng must both be valid coordinates")
			return
		}
		near = &p
	}

	results := idx.Search(q, near, limit)
	if results == nil {
		results = []gazetteer.Entry{}
	}
	httpx.WriteJSON(w, http.StatusOK, SearchResponse{Results: results})
}

func reverse(w http.ResponseWriter, r *http.Request, idx *gazetteer.Index, snap gazetteer.Snapper) {
	query := r.URL.Query()
	p, ok := parsePoint(query.Get("lat"), query.Get("lng"))
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_location", "lat and lng must both be valid coordinates")
		return
	}
	if !geo.Contains(p) {
		httpx.WriteError(w, http.StatusBadRequest, "outside_service_area", "that point is outside the service area")
		return
	}

	e, err := idx.Reverse(r.Context(), p, snap)
	switch {
	case errors.Is(err, gazetteer.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "not_found", "no address or street near that point")
	case errors.Is(err, osrm.ErrUnavailable):
		log.Printf("places: reverse: %v", err)
		httpx.WriteError(w, http.StatusBadGateway, "routing_unavailable", "street lookup is unavailable")
	case err != nil:
		log.Printf("places: reverse: %v", err)
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "failed to look up that point")
	default:
		httpx.WriteJSON(w, http.StatusOK, e)
	}
}

// parsePoint parses a lat/lng pair, rejecting non-numbers, NaN, Inf and
// out-of-range values.
func parsePoint(latStr, lngStr string) (events.Place, bool) {
	lat, err1 := strconv.ParseFloat(latStr, 64)
	lng, err2 := strconv.ParseFloat(lngStr, 64)
	if err1 != nil || err2 != nil || !(lat >= -90 && lat <= 90) || !(lng >= -180 && lng <= 180) {
		return events.Place{}, false
	}
	return events.Place{Lat: lat, Lng: lng}, true
}
