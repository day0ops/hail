// Package preflight checks, server side, that the demo is ready to present
// (spec 10): its dependencies answer, trips flow, no scenario is left on,
// the gateways are programmed, PUBLIC_URL works in a browser, and the CNI
// keeps workloads away from the outside-world stubs.
package preflight

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
)

// Check names, in report order.
const (
	CheckNATS              = "nats"
	CheckPostgres          = "postgres"
	CheckKeycloakJWKS      = "keycloak-jwks"
	CheckTripsFlowing      = "trips-flowing"
	CheckScenariosReverted = "scenarios-reverted"
	CheckGatewaysReady     = "gateways-ready"
	CheckPublicURL         = "public-url"
	CheckStubIsolation     = "stub-isolation"
)

const (
	// checkTimeout bounds each check; they run concurrently.
	checkTimeout = 3 * time.Second
	// stubTimeout bounds the direct-to-stub probe.
	stubTimeout = 2 * time.Second
	// tripsWindow is how recent the last trip event must be. A healthy fleet of
	// 20 cars pauses for up to about 45 s.
	tripsWindow = 60 * time.Second
)

// gateways must be Programmed: kgateway's ingress and the app waypoint.
var gateways = []string{"ingress", "waypoint"}

// Check is one preflight result.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Report is the GET /preflight body. OK is true when every check is. At is
// when the checks finished; the console compares it with the browser's clock.
type Report struct {
	OK     bool      `json:"ok"`
	Checks []Check   `json:"checks"`
	At     time.Time `json:"at"`
}

// NATS checks the NATS client connection.
type NATS interface {
	Check(ctx context.Context) error
}

// History is history-service's admin database check.
type History interface {
	DB(ctx context.Context) error
}

// Trips reports trip activity.
type Trips interface {
	LastTripEvent() time.Time
}

// Scenarios lists scenario state.
type Scenarios interface {
	List(ctx context.Context) ([]engine.ScenarioView, error)
}

// Checker runs the preflight checks.
type Checker struct {
	NATS      NATS
	History   History
	Trips     Trips
	Scenarios Scenarios
	Kube      kube.Client
	// Namespace holds the ingress and waypoint Gateways.
	Namespace string
	// JWKSURL is Keycloak's in-cluster JWKS endpoint.
	JWKSURL string
	// PublicURL is the origin browsers use.
	PublicURL string
	// StubAddr is host:port of an outside-world stub that only the egress
	// waypoint may reach.
	StubAddr string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
	// Now defaults to time.Now.
	Now func() time.Time
}

// Run runs every check concurrently, each bounded by its own timeout.
func (c *Checker) Run(ctx context.Context) Report {
	checks := []struct {
		name string
		run  func(context.Context) (string, error)
	}{
		{CheckNATS, c.nats},
		{CheckPostgres, c.postgres},
		{CheckKeycloakJWKS, c.jwks},
		{CheckTripsFlowing, c.trips},
		{CheckScenariosReverted, c.scenarios},
		{CheckGatewaysReady, c.gateways},
		{CheckPublicURL, c.publicURL},
		{CheckStubIsolation, c.stubIsolation},
	}
	r := Report{OK: true, Checks: make([]Check, len(checks))}
	var wg sync.WaitGroup
	for i, ch := range checks {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			detail, err := ch.run(ctx)
			if err != nil {
				detail = err.Error()
			}
			r.Checks[i] = Check{Name: ch.name, OK: err == nil, Detail: detail}
		})
	}
	wg.Wait()
	r.At = c.now().UTC()
	for _, ch := range r.Checks {
		r.OK = r.OK && ch.OK
	}
	return r
}

func (c *Checker) nats(ctx context.Context) (string, error) {
	if err := c.NATS.Check(ctx); err != nil {
		return "", err
	}
	return "connected, JetStream answering", nil
}

func (c *Checker) postgres(ctx context.Context) (string, error) {
	if err := c.History.DB(ctx); err != nil {
		return "", fmt.Errorf("history database: %w", err)
	}
	return "history database answering", nil
}

func (c *Checker) jwks(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.JWKSURL, nil)
	if err != nil {
		return "", err
	}
	client := c.HTTP
	if client == nil {
		client = httpx.Client()
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("jwks: status %d", resp.StatusCode)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return "", fmt.Errorf("jwks: decode: %w", err)
	}
	if len(set.Keys) == 0 {
		return "", errors.New("jwks: no keys")
	}
	return fmt.Sprintf("keys served: %d", len(set.Keys)), nil
}

func (c *Checker) trips(context.Context) (string, error) {
	last := c.Trips.LastTripEvent()
	if last.IsZero() {
		return "", errors.New("no trip event since ops-api started or the last reset")
	}
	age := c.now().Sub(last).Round(time.Second)
	if age > tripsWindow {
		return "", fmt.Errorf("last trip event %s ago", age)
	}
	return fmt.Sprintf("last trip event %s ago", age), nil
}

func (c *Checker) scenarios(ctx context.Context) (string, error) {
	views, err := c.Scenarios.List(ctx)
	if err != nil {
		return "", err
	}
	var active []string
	for _, v := range views {
		if v.CurrentStep != 0 {
			active = append(active, fmt.Sprintf("%s (step %d)", v.Name, v.CurrentStep))
		}
	}
	if len(active) > 0 {
		return "", errors.New("active: " + strings.Join(active, ", "))
	}
	return fmt.Sprintf("all %d at step 0", len(views)), nil
}

func (c *Checker) gateways(ctx context.Context) (string, error) {
	var notReady []string
	for _, name := range gateways {
		g, err := c.Kube.Get(ctx, kube.Gateways, c.Namespace, name)
		if err != nil {
			return "", err
		}
		conds, _, _ := unstructured.NestedSlice(g.Object, "status", "conditions")
		if programmed(conds) != "True" {
			notReady = append(notReady, name)
			continue
		}
		// kgateway reports the Gateway Programmed even when a listener is
		// not, such as HTTPS without its certificate.
		listeners, _, _ := unstructured.NestedSlice(g.Object, "status", "listeners")
		for _, l := range listeners {
			m, _ := l.(map[string]any)
			conds, _, _ := unstructured.NestedSlice(m, "conditions")
			if programmed(conds) == "False" {
				notReady = append(notReady, fmt.Sprintf("%s listener %v", name, m["name"]))
			}
		}
	}
	if len(notReady) > 0 {
		return "", errors.New("not programmed: " + strings.Join(notReady, ", "))
	}
	return strings.Join(gateways, ", ") + " programmed", nil
}

// programmed is the Programmed condition's status, or "" when there is none.
func programmed(conds []any) string {
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if ok && m["type"] == "Programmed" {
			status, _ := m["status"].(string)
			return status
		}
	}
	return ""
}

// publicURL accepts any https URL, or plain http on localhost: browsers
// disable crypto.subtle (PKCE) on any other plain-http origin.
func (c *Checker) publicURL(context.Context) (string, error) {
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute URL", c.PublicURL)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && u.Hostname() == "localhost":
	default:
		return "", fmt.Errorf("%s must be https, or http on localhost", c.PublicURL)
	}
	return c.PublicURL, nil
}

// stubIsolation tries to reach the stub directly. A TCP dial alone proves
// nothing in ambient mode: ztunnel accepts the connection locally before it
// connects upstream. So the probe also starts a TLS handshake, and the stub
// counts as reached when anything answers it: a certificate error, an
// alert, or bytes that are not TLS at all.
func (c *Checker) stubIsolation(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, stubTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", c.StubAddr)
	if err != nil {
		return "direct dial refused: " + summarize(err), nil
	}
	defer func() { _ = conn.Close() }()
	host, _, _ := net.SplitHostPort(c.StubAddr)
	tc := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	err = tc.HandshakeContext(ctx)
	var (
		certErr *tls.CertificateVerificationError
		alert   tls.AlertError
		record  tls.RecordHeaderError
	)
	if err == nil || errors.As(err, &certErr) || errors.As(err, &alert) || errors.As(err, &record) {
		return "", fmt.Errorf("%s answered a direct TLS handshake; NetworkPolicy is not enforced", c.StubAddr)
	}
	return "no direct answer within " + stubTimeout.String() + ": " + summarize(err), nil
}

func summarize(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, io.EOF):
		return "closed"
	}
	return err.Error()
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
