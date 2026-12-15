//go:build integration

package natsx_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/pkg/tracectx"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithSharedNATS(m))
}

// newTestStore provisions the RIDES/OPS streams and KV buckets on the shared
// NATS container, and returns a Store plus the underlying JetStream context
// for assertions the tests need to make directly. Tests keep to their own
// subjects.
func newTestStore(t *testing.T) (*natsx.Store, jetstream.JetStream) {
	t.Helper()
	return newStoreAt(t, testutil.SharedNATS(t))
}

// newEmptyTestStore is newTestStore on a fresh NATS container, for tests
// that assert on server-wide state.
func newEmptyTestStore(t *testing.T) (*natsx.Store, jetstream.JetStream) {
	t.Helper()
	return newStoreAt(t, testutil.StartNATS(t))
}

func newStoreAt(t *testing.T, url string) (*natsx.Store, jetstream.JetStream) {
	t.Helper()

	nc, js, err := natsx.Connect(url, "natsx-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	if err := natsx.EnsureInfra(context.Background(), js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}
	return &natsx.Store{JS: js}, js
}

// TestConnectReconnectsForever checks that Connect's connection never gives
// up reconnecting, so a long NATS outage heals without a restart.
func TestConnectReconnectsForever(t *testing.T) {
	nc, _, err := natsx.Connect(testutil.SharedNATS(t), "natsx-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	if nc.Opts.MaxReconnect != -1 || !nc.Opts.RetryOnFailedConnect {
		t.Fatalf("MaxReconnect = %d, RetryOnFailedConnect = %v, want -1 and true", nc.Opts.MaxReconnect, nc.Opts.RetryOnFailedConnect)
	}
}

func TestAppendExpectedSequence(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()

	tripID := "trip-seq"
	subject := natsx.TripSubject(tripID)

	e1, err := events.New(tripID, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
	if err != nil {
		t.Fatalf("new e1: %v", err)
	}
	seq1, err := store.Append(ctx, subject, 0, e1)
	if err != nil {
		t.Fatalf("append e1 at 0: %v", err)
	}
	if seq1 == 0 {
		t.Fatalf("want non-zero sequence")
	}

	// A different event, still expecting sequence 0: the subject already
	// has e1, so this must conflict rather than dedupe (its Msg-Id differs
	// from e1's).
	conflicting, err := events.New(tripID, 2, events.DriverAssigned,
		events.DriverAssignedData{DriverID: "d1"}, time.Now())
	if err != nil {
		t.Fatalf("new conflicting: %v", err)
	}
	if _, err := store.Append(ctx, subject, 0, conflicting); !errors.Is(err, natsx.ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}

	// The same event, now at the correct expected sequence, succeeds.
	seq2, err := store.Append(ctx, subject, seq1, conflicting)
	if err != nil {
		t.Fatalf("append at correct sequence: %v", err)
	}
	if seq2 <= seq1 {
		t.Fatalf("want seq2 > seq1, got %d, %d", seq2, seq1)
	}

	evs, lastSeq, err := store.Load(ctx, subject)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("want 2 events, got %d", len(evs))
	}
	if evs[0].Type != events.RideRequested || evs[1].Type != events.DriverAssigned {
		t.Fatalf("events out of order: %v", evs)
	}
	if lastSeq != seq2 {
		t.Fatalf("want lastSeq %d, got %d", seq2, lastSeq)
	}
}

func TestAppendDedupeMsgID(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()

	tripID := "trip-dedupe"
	subject := natsx.TripSubject(tripID)

	e, err := events.New(tripID, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}

	seq1, err := store.Append(ctx, subject, 0, e)
	if err != nil {
		t.Fatalf("first append: %v", err)
	}

	// A caller that reloads before retrying now sees subject's last
	// sequence as seq1, which already reflects e. Retrying Append with
	// that now-current expectedLastSeq passes the sequence check and hits
	// the Nats-Msg-Id dedupe instead of storing e again.
	seq2, err := store.Append(ctx, subject, seq1, e)
	if err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	if seq2 != seq1 {
		t.Fatalf("want same sequence on dedupe hit, got %d and %d", seq1, seq2)
	}

	evs, lastSeq, err := store.Load(ctx, subject)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("want 1 stored event, got %d", len(evs))
	}
	if lastSeq != seq1 {
		t.Fatalf("want lastSeq %d, got %d", seq1, lastSeq)
	}
}

func TestTraceHeadersRoundTrip(t *testing.T) {
	store, js := newTestStore(t)

	const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := tracectx.FromHeader(context.Background(), func(k string) string {
		if k == "traceparent" {
			return traceparent
		}
		return ""
	})

	tripID := "trip-trace"
	subject := natsx.TripSubject(tripID)
	e, err := events.New(tripID, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	if _, err := store.Append(ctx, subject, 0, e); err != nil {
		t.Fatalf("append: %v", err)
	}

	cons, err := js.OrderedConsumer(context.Background(), natsx.RidesStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject},
	})
	if err != nil {
		t.Fatalf("ordered consumer: %v", err)
	}
	msg, err := cons.Next()
	if err != nil {
		t.Fatalf("next: %v", err)
	}

	_, gotCtx, err := natsx.EnvelopeFromMsg(msg)
	if err != nil {
		t.Fatalf("envelope from msg: %v", err)
	}

	var got string
	tracectx.InjectHeader(gotCtx, func(k, v string) {
		if k == "traceparent" {
			got = v
		}
	})
	if got != traceparent {
		t.Fatalf("traceparent not propagated: want %q, got %q", traceparent, got)
	}
}

func TestEnsureInfraIdempotent(t *testing.T) {
	url := testutil.StartNATS(t)
	nc, js, err := natsx.Connect(url, "natsx-infra-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	ctx := context.Background()

	// Pre-create RIDES with a config that differs from the constants, to
	// verify EnsureInfra updates an existing stream in place.
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:     natsx.RidesStream,
		Subjects: []string{"trips.*", "payments.*"},
		Storage:  jetstream.FileStorage,
		MaxAge:   time.Hour,
	}); err != nil {
		t.Fatalf("pre-create RIDES: %v", err)
	}

	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatalf("first ensure infra: %v", err)
	}
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatalf("second ensure infra: %v", err)
	}

	rides, err := js.Stream(ctx, natsx.RidesStream)
	if err != nil {
		t.Fatalf("stream %s: %v", natsx.RidesStream, err)
	}
	ridesInfo, err := rides.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if ridesInfo.Config.MaxAge != 24*time.Hour {
		t.Fatalf("want RIDES max age 24h, got %v", ridesInfo.Config.MaxAge)
	}
	if ridesInfo.Config.Storage != jetstream.FileStorage {
		t.Fatalf("want RIDES file storage, got %v", ridesInfo.Config.Storage)
	}
	if !slices.Equal(ridesInfo.Config.Subjects, []string{"trips.*", "payments.*"}) {
		t.Fatalf("want RIDES subjects [trips.* payments.*], got %v", ridesInfo.Config.Subjects)
	}
	if ridesInfo.Config.Replicas != 1 {
		t.Fatalf("want RIDES replicas 1, got %d", ridesInfo.Config.Replicas)
	}

	ops, err := js.Stream(ctx, natsx.OpsStream)
	if err != nil {
		t.Fatalf("stream %s: %v", natsx.OpsStream, err)
	}
	opsInfo, err := ops.Info(ctx)
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if opsInfo.Config.MaxAge != time.Hour {
		t.Fatalf("want OPS max age 1h, got %v", opsInfo.Config.MaxAge)
	}
	if opsInfo.Config.Storage != jetstream.MemoryStorage {
		t.Fatalf("want OPS memory storage, got %v", opsInfo.Config.Storage)
	}
	if !slices.Equal(opsInfo.Config.Subjects, []string{"ops.>"}) {
		t.Fatalf("want OPS subjects [ops.>], got %v", opsInfo.Config.Subjects)
	}
	if opsInfo.Config.Replicas != 1 {
		t.Fatalf("want OPS replicas 1, got %d", opsInfo.Config.Replicas)
	}

	// driver_positions keeps a shorter TTL than the reservation buckets: it
	// bounds a stale position, not a trip's reservations. The join code
	// never expires.
	wantTTL := map[string]time.Duration{
		natsx.DriverPositionsBucket:   10 * time.Minute,
		natsx.DriverAssignmentsBucket: 30 * time.Minute,
		natsx.ActiveRidesBucket:       30 * time.Minute,
		natsx.JoinBucket:              0,
	}
	for bucket, want := range wantTTL {
		kv, err := js.KeyValue(ctx, bucket)
		if err != nil {
			t.Fatalf("bucket %s: %v", bucket, err)
		}
		status, err := kv.Status(ctx)
		if err != nil {
			t.Fatalf("bucket %s status: %v", bucket, err)
		}
		if status.TTL() != want {
			t.Fatalf("bucket %s: want TTL %v, got %v", bucket, want, status.TTL())
		}
	}

	positions, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatalf("bucket %s: %v", natsx.DriverPositionsBucket, err)
	}
	positionsStatus, err := positions.Status(ctx)
	if err != nil {
		t.Fatalf("bucket %s status: %v", natsx.DriverPositionsBucket, err)
	}
	if positionsStatus.History() != 1 {
		t.Fatalf("want %s history 1, got %d", natsx.DriverPositionsBucket, positionsStatus.History())
	}
}

// TestLoadCleansUpConsumer asserts Load doesn't leave its ephemeral ordered
// consumer behind on RIDES, for an empty subject (the early return) and one
// with events (the full replay): trip-service calls Load on every command,
// so a leak here would pile up into thousands of lingering consumers.
func TestLoadCleansUpConsumer(t *testing.T) {
	store, js := newEmptyTestStore(t)
	ctx := context.Background()

	rides, err := js.Stream(ctx, natsx.RidesStream)
	if err != nil {
		t.Fatalf("stream %s: %v", natsx.RidesStream, err)
	}

	full := "trip-cleanup-full"
	e, err := events.New(full, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	if _, err := store.Append(ctx, natsx.TripSubject(full), 0, e); err != nil {
		t.Fatalf("append: %v", err)
	}

	for i := 0; i < 5; i++ {
		if _, _, err := store.Load(ctx, natsx.TripSubject("trip-cleanup")); err != nil {
			t.Fatalf("load empty #%d: %v", i, err)
		}
		evs, _, err := store.Load(ctx, natsx.TripSubject(full))
		if err != nil {
			t.Fatalf("load full #%d: %v", i, err)
		}
		if len(evs) != 1 {
			t.Fatalf("load full #%d: %d events, want 1", i, len(evs))
		}
	}

	count := 0
	for range rides.ListConsumers(ctx).Info() {
		count++
	}
	if count != 0 {
		t.Fatalf("want 0 consumers left on %s after Load, got %d", natsx.RidesStream, count)
	}
}

// TestLoadSkipMalformed checks that a replay with SkipMalformed returns the
// good events around poison messages (including a trailing one) and
// advances lastSeq past them, while a default Store fails on the same data.
// It runs on its own server since the poison messages stay in the stream.
func TestLoadSkipMalformed(t *testing.T) {
	store, js := newEmptyTestStore(t)
	ctx := context.Background()

	appendEvent := func(id string) {
		t.Helper()
		e, err := events.New(id, 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, time.Now())
		if err != nil {
			t.Fatalf("new envelope: %v", err)
		}
		if _, err := store.Append(ctx, natsx.TripSubject(id), 0, e); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	appendEvent("poison-good-a")
	if _, err := js.Publish(ctx, natsx.TripSubject("poison-bad-1"), []byte("not json")); err != nil {
		t.Fatalf("publish poison: %v", err)
	}
	appendEvent("poison-good-b")
	ack, err := js.Publish(ctx, natsx.TripSubject("poison-bad-2"), []byte("{"))
	if err != nil {
		t.Fatalf("publish trailing poison: %v", err)
	}

	const filter = "trips.*"
	if _, _, err := store.Load(ctx, filter); err == nil {
		t.Fatal("Load with poison messages succeeded, want an error")
	}

	tolerant := &natsx.Store{JS: js, SkipMalformed: true}
	evs, lastSeq, err := tolerant.Load(ctx, filter)
	if err != nil {
		t.Fatalf("Load with SkipMalformed: %v", err)
	}
	if len(evs) != 2 || evs[0].AggregateID != "poison-good-a" || evs[1].AggregateID != "poison-good-b" {
		t.Fatalf("events = %+v, want poison-good-a and poison-good-b", evs)
	}
	if lastSeq != ack.Sequence {
		t.Fatalf("lastSeq = %d, want %d (the trailing poison message)", lastSeq, ack.Sequence)
	}
}
