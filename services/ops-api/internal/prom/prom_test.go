package prom_test

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/day0ops/hail/services/ops-api/internal/prom"
)

func serve(t *testing.T, status int, body string) *prom.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != "up" {
			t.Errorf("request %s, want /api/v1/query?query=up", r.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &prom.Client{BaseURL: srv.URL + "/", HTTP: srv.Client()}
}

// TestQueryParsesVector checks labels and values, including NaN.
func TestQueryParsesVector(t *testing.T) {
	c := serve(t, http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[
		{"metric":{"version":"v1"},"value":[1,"2.5"]},
		{"metric":{"version":"v2"},"value":[1,"NaN"]}]}}`)
	got, err := c.Query(context.Background(), "up")
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(got) != 2 || got[0].Labels["version"] != "v1" || got[0].Value != 2.5 || !math.IsNaN(got[1].Value) {
		t.Fatalf("Query = %+v, want v1=2.5 and v2=NaN", got)
	}
}

// TestQueryEmptyIsNotAnError checks that a query matching no series
// returns no samples and no error.
func TestQueryEmptyIsNotAnError(t *testing.T) {
	c := serve(t, http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	got, err := c.Query(context.Background(), "up")
	if err != nil || len(got) != 0 {
		t.Fatalf("Query = %v, %v; want no samples and no error", got, err)
	}
}

// TestQueryReportsErrors checks that a failed query and a non-JSON body
// are errors.
func TestQueryReportsErrors(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"bad query": {http.StatusBadRequest, `{"status":"error","errorType":"bad_data","error":"parse error"}`},
		"not json":  {http.StatusBadGateway, `upstream down`},
		"matrix":    {http.StatusOK, `{"status":"success","data":{"resultType":"matrix","result":[]}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := serve(t, tc.status, tc.body).Query(context.Background(), "up"); err == nil {
				t.Fatal("Query succeeded, want an error")
			}
		})
	}
}
