// Package natsx is the JetStream layer every Hail service builds on: the
// RIDES event store, the reservation KV buckets (via pkg/kv), and infra
// provisioning so a service's startup alone is enough to create or update
// the streams and buckets it needs.
package natsx

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Event-Type header carried on every RIDES message, alongside the standard
// Nats-Msg-Id and Nats-Expected-Last-Subject-Sequence headers.
const eventTypeHeader = "Event-Type"

// initialConnectTimeout bounds how long Connect waits for a NATS server that
// isn't reachable yet, e.g. on a first install where every pod starts at
// once.
const initialConnectTimeout = 30 * time.Second

// ErrNotConnected is returned by Connect when no NATS server became
// reachable within the initial connect timeout.
var ErrNotConnected = errors.New("natsx: nats server not reachable")

// Connect dials url, naming the connection name (shown in NATS monitoring),
// and returns both the core connection and a JetStream context derived from
// it. Callers should keep nc around to Drain/Close on shutdown.
//
// The connection reconnects forever, so a NATS outage of any length heals
// on its own. If it closes for any reason other than the caller's own
// Close or Drain, the process exits so Kubernetes restarts it: a service
// gating readiness on the connection would otherwise stay unready for good.
// Shut down with natsx.Drain rather than (*nats.Conn).Drain, so a socket
// error mid-drain isn't mistaken for an unexpected close.
func Connect(url, name string) (*nats.Conn, jetstream.JetStream, error) {
	return connect(url, name, initialConnectTimeout)
}

func connect(url, name string, timeout time.Duration) (*nats.Conn, jetstream.JetStream, error) {
	connected := make(chan struct{})
	var once sync.Once
	nc, err := nats.Connect(url,
		nats.Name(name),
		nats.MaxReconnects(-1),
		nats.RetryOnFailedConnect(true),
		nats.ConnectHandler(func(*nats.Conn) { once.Do(func() { close(connected) }) }),
		nats.NoCallbacksAfterClientClose(),
		nats.ClosedHandler(closedHandler(name, log.Fatalf)),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("natsx: connect to %s: %w", url, err)
	}
	if !nc.IsConnected() {
		select {
		case <-connected:
		case <-time.After(timeout):
			nc.Close()
			return nil, nil, fmt.Errorf("natsx: connect to %s within %s: %w", url, timeout, ErrNotConnected)
		}
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("natsx: create jetstream context: %w", err)
	}
	return nc, js, nil
}

// draining holds the connections Drain was called on.
var draining sync.Map

// Drain starts draining nc and marks the eventual close as intentional, so a
// socket error during shutdown doesn't make Connect's closed handler exit
// the process non-zero. It returns once draining has started, not when it
// has finished.
func Drain(nc *nats.Conn) error {
	draining.Store(nc, struct{}{})
	if err := nc.Drain(); err != nil {
		draining.Delete(nc)
		return err
	}
	return nil
}

// closedHandler exits through fatal when a connection closes without Drain
// having been called on it.
func closedHandler(name string, fatal func(format string, args ...any)) nats.ConnHandler {
	return func(c *nats.Conn) {
		if _, intentional := draining.LoadAndDelete(c); intentional {
			return
		}
		fatal("natsx: connection %s closed: %v", name, c.LastError())
	}
}

// TripSubject returns the RIDES subject a trip aggregate's events are
// appended to.
func TripSubject(id string) string {
	return "trips." + id
}

// PaymentSubject returns the RIDES subject a trip's payment outcome is
// appended to.
func PaymentSubject(id string) string {
	return "payments." + id
}

// reservationTTL is the safety-net TTL for the reservation buckets
// (driver_assignments, active_rides): a service that crashes before
// releasing a hold still has it expire. It is sized for a realistic worst
// case, a pickup from the nearest of several idle drivers plus one
// cross-service-area trip leg at the driver simulator's speed cap, not an
// absolute guarantee: a rare run of two long legs on top of dispatch's own
// retry window could still exceed it.
const reservationTTL = 30 * time.Minute

// positionsTTL is the TTL for driver_positions. It is unrelated to how long
// a trip can take: matching only trusts a position within its own 30s
// staleness window, so this just bounds how long a crashed driver
// simulator's last position lingers.
const positionsTTL = 10 * time.Minute
