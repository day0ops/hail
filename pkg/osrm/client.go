// Package osrm is Hail's client for the self-hosted OSRM routing
// service (images/osrm): real-road routes and nearest-street
// lookups used by matching, driver-simulator and the route API.
package osrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
)

// ErrNoRoute is returned by Route and Nearest when OSRM responds with a
// non-"Ok" code (e.g. "NoRoute", "NoSegment"): the request reached OSRM but
// it found nothing usable. OSRM reports this both as 200 with a non-"Ok"
// body code and, for an unroutable or malformed coordinate, as 400 with the
// same shape of body; both map to ErrNoRoute.
var ErrNoRoute = errors.New("osrm: no route found")

// ErrUnavailable is returned by Route and Nearest for any other failure: a
// non-2xx status without a recognizable OSRM error code, a transport error,
// a timeout, or an unparseable response.
var ErrUnavailable = errors.New("osrm: service unavailable")

// codeBody is the error body shape OSRM returns on a non-2xx response, e.g.
// {"code":"NoSegment","message":"..."}.
type codeBody struct {
	Code string `json:"code"`
}

// errStatus classifies a non-2xx OSRM response: 400 carries a body whose
// "code" names what went wrong (NoRoute, NoSegment, InvalidQuery, ...),
// which this client treats the same as a 200 with a non-"Ok" code. Any
// other status, or a 400 whose body doesn't parse into a usable code, is
// ErrUnavailable: OSRM itself is failing, not just this particular query.
func errStatus(status int, body io.Reader) error {
	if status == http.StatusBadRequest {
		var cb codeBody
		if err := json.NewDecoder(body).Decode(&cb); err == nil && cb.Code != "" && cb.Code != "Ok" {
			return fmt.Errorf("%w: osrm code %q", ErrNoRoute, cb.Code)
		}
	}
	return fmt.Errorf("%w: osrm returned %d", ErrUnavailable, status)
}

// Route is a driving route between two points: the road-following geometry
// (overview=full) and OSRM's own distance and duration estimates.
type Route struct {
	Points    []events.Place
	DistanceM float64
	DurationS float64
}

// Client calls OSRM's HTTP API (osrm-routed, images/osrm).
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return httpx.Client()
}

// routeResponse is the subset of OSRM's /route/v1/driving response this
// client reads.
type routeResponse struct {
	Code   string `json:"code"`
	Routes []struct {
		Distance float64 `json:"distance"`
		Duration float64 `json:"duration"`
		Geometry struct {
			Coordinates [][2]float64 `json:"coordinates"`
		} `json:"geometry"`
	} `json:"routes"`
}

// Route calls OSRM's GET /route/v1/driving for the driving route from from
// to to, requesting the full geometry as GeoJSON. It returns ErrNoRoute if
// OSRM reports a non-"Ok" code (whether as 200 or 400), and ErrUnavailable
// for any other failure.
func (c *Client) Route(ctx context.Context, from, to events.Place) (Route, error) {
	url := fmt.Sprintf("%s/route/v1/driving/%f,%f;%f,%f?overview=full&geometries=geojson",
		c.BaseURL, from.Lng, from.Lat, to.Lng, to.Lat)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Route{}, fmt.Errorf("%w: build request: %w", ErrUnavailable, err)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return Route{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Route{}, errStatus(resp.StatusCode, resp.Body)
	}

	var rr routeResponse
	if err := json.NewDecoder(resp.Body).Decode(&rr); err != nil {
		return Route{}, fmt.Errorf("%w: decode response: %w", ErrUnavailable, err)
	}
	if rr.Code != "Ok" {
		return Route{}, fmt.Errorf("%w: osrm code %q", ErrNoRoute, rr.Code)
	}
	if len(rr.Routes) == 0 {
		return Route{}, fmt.Errorf("%w: osrm returned no routes", ErrNoRoute)
	}

	route := rr.Routes[0]
	points := make([]events.Place, len(route.Geometry.Coordinates))
	for i, c := range route.Geometry.Coordinates {
		points[i] = events.Place{Lng: c[0], Lat: c[1]}
	}

	return Route{
		Points:    points,
		DistanceM: route.Distance,
		DurationS: route.Duration,
	}, nil
}

// nearestResponse is the subset of OSRM's /nearest/v1/driving response this
// client reads.
type nearestResponse struct {
	Code      string `json:"code"`
	Waypoints []struct {
		Location [2]float64 `json:"location"`
		Name     string     `json:"name"`
	} `json:"waypoints"`
}

// Nearest calls OSRM's GET /nearest/v1/driving to snap p to the nearest
// routable point, returning that point and the street name OSRM reports for
// it (empty if OSRM has no name for the segment). It returns ErrNoRoute if
// OSRM reports a non-"Ok" code (whether as 200 or 400), and ErrUnavailable
// for any other failure.
func (c *Client) Nearest(ctx context.Context, p events.Place) (events.Place, string, error) {
	url := fmt.Sprintf("%s/nearest/v1/driving/%f,%f", c.BaseURL, p.Lng, p.Lat)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return events.Place{}, "", fmt.Errorf("%w: build request: %w", ErrUnavailable, err)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return events.Place{}, "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return events.Place{}, "", errStatus(resp.StatusCode, resp.Body)
	}

	var nr nearestResponse
	if err := json.NewDecoder(resp.Body).Decode(&nr); err != nil {
		return events.Place{}, "", fmt.Errorf("%w: decode response: %w", ErrUnavailable, err)
	}
	if nr.Code != "Ok" {
		return events.Place{}, "", fmt.Errorf("%w: osrm code %q", ErrNoRoute, nr.Code)
	}
	if len(nr.Waypoints) == 0 {
		return events.Place{}, "", fmt.Errorf("%w: osrm returned no waypoints", ErrNoRoute)
	}

	wp := nr.Waypoints[0]
	return events.Place{Lng: wp.Location[0], Lat: wp.Location[1]}, wp.Name, nil
}
