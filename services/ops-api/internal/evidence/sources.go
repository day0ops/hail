package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/tracectx"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/prom"
)

const (
	// promEvery matches Prometheus's 5 s scrape interval.
	promEvery    = 5 * time.Second
	promTimeout  = 4 * time.Second
	podsEvery    = time.Second // query-service can be back within two
	podsTimeout  = 2 * time.Second
	querySvcPods = "app=query-service"
)

// Querier runs a Prometheus instant query.
type Querier interface {
	Query(ctx context.Context, q string) ([]prom.Sample, error)
}

// Sources are where Run reads evidence from.
type Sources struct {
	JS jetstream.JetStream
	// Positions is the driver_positions bucket.
	Positions jetstream.KeyValue
	Prom      Querier
	Kube      kube.Client
	// Namespace holds the query-service pods.
	Namespace string
}

// Run feeds a from s until ctx is done. It returns nil on ctx cancellation
// and an error as soon as a NATS source stops on its own; Prometheus and
// Kubernetes failures only null their fields.
func (a *Aggregator) Run(ctx context.Context, s Sources) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	wg.Add(2)
	go func() { defer wg.Done(); a.pollProm(ctx, s.Prom) }()
	go func() { defer wg.Done(); a.pollPods(ctx, s.Kube, s.Namespace) }()

	errc := make(chan error, 3)
	go func() { errc <- a.followRides(ctx, s.JS) }()
	go func() { errc <- a.followOps(ctx, s.JS) }()
	go func() { errc <- a.watchDrivers(ctx, s.Positions) }()
	for range 3 {
		if err := <-errc; err != nil && ctx.Err() == nil {
			return err
		}
	}
	return nil
}

// followRides replays RIDES from the start to rebuild the trip map, then
// follows it. Only events after the backlog are relayed to the feed.
func (a *Aggregator) followRides(ctx context.Context, js jetstream.JetStream) error {
	live := false
	onStart := func(pending uint64) { live = pending == 0 }
	return natsx.Follow(ctx, js, []string{"trips.*", "payments.*"}, 0, onStart, func(m jetstream.Msg) error {
		meta, err := m.Metadata()
		if err != nil {
			log.Printf("ops-api: rides metadata: %v", err)
			return nil
		}
		e, _, err := natsx.EnvelopeFromMsg(m)
		if err != nil {
			log.Printf("ops-api: skip rides message %d: %v", meta.Sequence.Stream, err)
		} else {
			a.ride(time.Now(), e, meta.Timestamp, tracectx.TraceID(m.Headers().Get), live)
		}
		if meta.NumPending == 0 {
			live = true
		}
		return nil
	})
}

func (a *Aggregator) followOps(ctx context.Context, js jetstream.JetStream) error {
	subjects := []string{QuoteSubject, MatchSubject, ReplaySubject, StepSubject, ProbeSubject}
	return natsx.FollowOps(ctx, js, subjects, func(m jetstream.Msg) error {
		meta, err := m.Metadata()
		if err != nil {
			log.Printf("ops-api: ops metadata: %v", err)
			return nil
		}
		if err := a.ops(time.Now(), m.Subject(), m.Data(), meta.Timestamp); err != nil {
			log.Printf("ops-api: skip %s message %d: %v", m.Subject(), meta.Sequence.Stream, err)
		}
		return nil
	})
}

// ops records one OPS message published at at.
func (a *Aggregator) ops(now time.Time, subject string, data []byte, at time.Time) error {
	switch subject {
	case QuoteSubject:
		var q QuoteEvent
		if err := json.Unmarshal(data, &q); err != nil {
			return err
		}
		a.quote(now, at, q)
	case MatchSubject:
		var m MatchEvent
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}
		a.match(now, at, m)
	case ReplaySubject:
		var r ReplayEvent
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		r.At = at
		a.replay(r)
	case StepSubject:
		var s StepEvent
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		a.step(s)
	case ProbeSubject:
		var p api.ProbeResult
		if err := json.Unmarshal(data, &p); err != nil {
			return err
		}
		a.probe(p)
	}
	return nil
}

func (a *Aggregator) watchDrivers(ctx context.Context, kv jetstream.KeyValue) error {
	w, err := kv.WatchAll(ctx)
	if err != nil {
		return fmt.Errorf("evidence: watch %s: %w", natsx.DriverPositionsBucket, err)
	}
	defer func() { _ = w.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-w.Updates():
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("evidence: driver watch closed unexpectedly")
			}
			if e == nil { // initial values delivered
				continue
			}
			if e.Operation() != jetstream.KeyValuePut {
				a.removeDriver(e.Key())
				continue
			}
			var p sim.DriverPosition
			if err := json.Unmarshal(e.Value(), &p); err != nil {
				log.Printf("ops-api: poison position %s: %v", e.Key(), err)
				continue
			}
			a.setDriver(e.Key(), p.UpdatedAt)
		}
	}
}

// every runs fn now and then every d until ctx is done.
func every(ctx context.Context, d time.Duration, fn func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		fn()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// failureLog logs a poller's failures when they start, change or clear,
// not on every poll.
type failureLog struct {
	what string
	last string
}

func (l *failureLog) report(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	switch msg {
	case l.last:
	case "":
		log.Printf("ops-api: %s recovered", l.what)
	default:
		log.Printf("ops-api: %s: %s", l.what, msg)
	}
	l.last = msg
}

func (a *Aggregator) pollProm(ctx context.Context, q Querier) {
	fl := failureLog{what: "prometheus query"}
	every(ctx, promEvery, func() {
		qctx, cancel := context.WithTimeout(ctx, promTimeout)
		defer cancel()
		v, err := queryProm(qctx, q)
		if ctx.Err() != nil {
			return
		}
		fl.report(err)
		a.setProm(v)
	})
}

// queryProm runs every evidence query. A failed query leaves its fields nil
// and is reported in the returned error.
func queryProm(ctx context.Context, q Querier) (promValues, error) {
	var v promValues
	var errs []error
	scalar := func(query string) *float64 {
		s, err := q.Query(ctx, query)
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if len(s) == 0 {
			return nil
		}
		return finite(s[0].Value)
	}
	if s, err := q.Query(ctx, queryETAP50); err != nil {
		errs = append(errs, err)
	} else {
		for _, x := range s {
			switch x.Labels["version"] {
			case "v1":
				v.etaV1 = finite(x.Value)
			case "v2":
				v.etaV2 = finite(x.Value)
			}
		}
	}
	v.mirrored = scalar(queryMirrored)
	v.retries = scalar(queryRetries)
	v.ejections = scalar(queryEjections)
	v.http4xx = scalar(query4xx)
	v.http5xx = scalar(query5xx)
	return v, errors.Join(errs...)
}

func (a *Aggregator) pollPods(ctx context.Context, k kube.Client, ns string) {
	fl := failureLog{what: "list query-service pods"}
	every(ctx, podsEvery, func() {
		lctx, cancel := context.WithTimeout(ctx, podsTimeout)
		defer cancel()
		pods, err := k.List(lctx, kube.Pods, ns, querySvcPods)
		if ctx.Err() != nil {
			return
		}
		fl.report(err)
		if err != nil {
			a.setRebuilding(nil)
			return
		}
		r := rebuilding(pods)
		a.setRebuilding(&r)
	})
}

// rebuilding reports whether query-service is down or replaying: no pods,
// or any pod terminating or not Ready.
func rebuilding(pods []unstructured.Unstructured) bool {
	if len(pods) == 0 {
		return true
	}
	for _, p := range pods {
		if p.GetDeletionTimestamp() != nil || !podReady(p) {
			return true
		}
	}
	return false
}

func podReady(p unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(p.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if ok && m["type"] == "Ready" {
			return m["status"] == "True"
		}
	}
	return false
}
